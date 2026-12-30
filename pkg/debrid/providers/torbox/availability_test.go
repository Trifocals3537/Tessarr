package torbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/pkg/debrid/common"
	"golang.org/x/sync/singleflight"
)

// A sweep may see a download that was added or finished after a previous
// sweep read the account list. Neither list result proves the file is gone.
func TestCheckFileRefreshesNegativeListEvidence(t *testing.T) {
	for _, test := range []struct{ name, extra string }{
		{"new download", ""},
		{"now complete", `,{"id":42,"hash":"` + cachedCheckTestHash + `","download_present":false,"download_finished":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var lists, details atomic.Int32
			tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/torrents/mylist":
					lists.Add(1)
					if r.URL.Query().Get("offset") == "0" {
						fmt.Fprintf(w, `{"success":true,"data":[{"id":7,"hash":"existing","download_present":true,"download_finished":true}%s]}`, test.extra)
					} else {
						fmt.Fprint(w, `{"success":true,"data":[]}`)
					}
				case "/api/torrents/myitem":
					details.Add(1)
					q := r.URL.Query()
					if r.Method != "GET" || q.Get("id") != "42" || q.Get("bypass_cache") != "true" || q.Get("files") != "false" {
						t.Errorf("unexpected refresh: %s %s", r.Method, r.URL)
					}
					fmt.Fprintf(w, `{"success":true,"data":{"id":42,"hash":"%s","download_present":true,"download_finished":true}}`, cachedCheckTestHash)
				default:
					t.Errorf("unexpected request: %s", r.URL)
				}
			})
			if err := tb.CheckFile(t.Context(), "existing", "7"); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 8; i++ {
				if err := tb.CheckFile(t.Context(), cachedCheckTestHash, fmt.Sprintf("torbox://42/%d", i)); err != nil {
					t.Fatalf("available file %d marked unavailable: %v", i, err)
				}
			}
			if lists.Load() != 2 || details.Load() != 1 {
				t.Fatalf("list pages = %d, single-item requests = %d", lists.Load(), details.Load())
			}
		})
	}
}

func TestCheckFileRequiresAuthoritativeAbsence(t *testing.T) {
	for _, test := range []struct {
		name     string
		status   int
		response string
		absent   bool
	}{
		{"documented absence", 404, `{"success":true,"data":null}`, true},
		{"no longer present", 200, `{"success":true,"data":{"id":42,"hash":"abc","download_present":false,"download_finished":true}}`, true},
		{"proxy 404", 404, "not found", false},
		{"missing data", 404, `{"success":true}`, false},
		{"provider error", 404, `{"success":true,"error":"AUTH_ERROR","data":null}`, false},
		{"denied", 403, `{"success":true,"data":null}`, false},
		{"empty success", 200, `{"success":true,"data":null}`, false},
		{"different ID", 200, `{"success":true,"data":{"id":43,"hash":"abc","download_present":false,"download_finished":true}}`, false},
		{"different hash", 200, `{"success":true,"data":{"id":42,"hash":"def","download_present":false,"download_finished":true}}`, false},
		{"missing flag", 200, `{"success":true,"data":{"id":42,"hash":"abc","download_finished":true}}`, false},
		{"unfinished", 200, `{"success":true,"data":{"id":42,"hash":"abc","download_present":false,"download_finished":false}}`, false},
		{"truncated", 200, `{"success":true,"data":{`, false},
		{"bad gateway", 502, `{"success":true,"data":null}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/torrents/mylist" {
					fmt.Fprint(w, `{"success":true,"data":[]}`)
					return
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.response)
			})
			err := tb.CheckFile(t.Context(), "ABC", "torbox://42/7")
			if err == nil || errors.Is(err, customerror.HosterUnavailableError) != test.absent {
				t.Fatalf("absence = %v, error = %v", test.absent, err)
			}
		})
	}
}

func TestCheckFileCoalescesRefreshAndLetsWaitersCancel(t *testing.T) {
	var lists, details atomic.Int32
	entered := make(chan struct{})
	resume := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/torrents/mylist" {
			lists.Add(1)
			fmt.Fprint(w, `{"success":true,"data":[]}`)
			return
		}
		if details.Add(1) == 1 {
			close(entered)
		}
		<-resume
		fmt.Fprint(w, `{"success":true,"data":{"id":42,"hash":"abc","download_present":true,"download_finished":true}}`)
	})
	defer unblock()
	const clients = 24
	results := make(chan error, clients)
	for i := range clients {
		go func() { results <- tb.CheckFile(t.Context(), "abc", fmt.Sprintf("torbox://42/%d", i)) }()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := tb.CheckFile(ctx, "abc", "42"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled waiter = %v", err)
	}
	unblock()
	for range clients {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if lists.Load() != 1 || details.Load() != 1 {
		t.Fatalf("list calls = %d, exact lookups = %d", lists.Load(), details.Load())
	}
}

// The waiter's Done channel is read after it joins the in-flight request.
// Signal that point so the initiating caller can be canceled without sleeps.
type availabilityWaiter struct {
	context.Context
	joined func()
}

func (c availabilityWaiter) Done() <-chan struct{} {
	c.joined()
	return c.Context.Done()
}

func TestCheckFileOwnerCancellation(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, waiterID string }{
		{"list shared by different torrents", "/api/torrents/mylist", "43"},
		{"lookup shared by different files", "/api/torrents/myitem", "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			entered := make(chan struct{})
			var attempts atomic.Int32
			tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.endpoint && attempts.Add(1) == 1 {
					close(entered)
					select {
					case <-r.Context().Done():
					case <-ctx.Done():
					}
					return
				}
				if r.URL.Path == "/api/torrents/mylist" {
					fmt.Fprint(w, `{"success":true,"data":[]}`)
					return
				}
				if r.URL.Path != "/api/torrents/myitem" || r.URL.Query().Get("id") != tc.waiterID {
					t.Errorf("unexpected lookup: %s", r.URL)
				}
				fmt.Fprintf(w, `{"success":true,"data":{"id":%s,"hash":"hash%s","download_present":true,"download_finished":true}}`, tc.waiterID, tc.waiterID)
			})

			owner, cancel := context.WithCancel(ctx)
			defer cancel()
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- tb.CheckFile(owner, "hash42", "torbox://42/1") }()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("first lookup did not start")
			}

			joined := make(chan struct{})
			waiter := availabilityWaiter{ctx, sync.OnceFunc(func() { close(joined) })}
			go func() { second <- tb.CheckFile(waiter, "hash"+tc.waiterID, "torbox://"+tc.waiterID+"/2") }()
			select {
			case <-joined:
			case <-ctx.Done():
				t.Fatal("waiter did not join the shared lookup")
			}
			cancel()
			if err := <-first; !errors.Is(err, context.Canceled) {
				t.Fatalf("initiating caller got %v", err)
			}
			if err := <-second; err != nil {
				t.Fatalf("live waiter inherited another caller's cancellation: %v", err)
			}
			if got := attempts.Load(); got != 2 {
				t.Fatalf("expected one canceled attempt and one retry, got %d requests", got)
			}
		})
	}
}

func TestSharedAvailabilityDoesNotRetryProviderErrors(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		var group singleflight.Group
		calls := 0
		_, err := sharedAvailability(t.Context(), &group, "lookup", func() (any, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("unexpected retry")
			}
			return nil, fmt.Errorf("provider request: %w", cause)
		})
		if !errors.Is(err, cause) || calls != 1 {
			t.Fatalf("provider error %v: got %v after %d calls", cause, err, calls)
		}
	}
}

func TestCheckFileRejectsLateAbsenceAfterRecovery(t *testing.T) {
	var lists atomic.Int32
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/torrents/mylist" {
			if lists.Add(1) == 2 {
				fmt.Fprint(w, `{"success":true,"data":[{"id":42,"hash":"abc","download_present":true,"download_finished":true}]}`)
			} else {
				fmt.Fprint(w, `{"success":true,"data":[]}`)
			}
			return
		}
		close(entered)
		<-resume
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"success":true,"data":null}`)
	})
	defer unblock()
	check := func() error { return tb.CheckFile(t.Context(), "abc", "torbox://42/7") }
	first := make(chan error, 1)
	go func() { first <- check() }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh")
	}
	tb.availability.mu.Lock()
	tb.availability.expires = time.Time{}
	tb.availability.mu.Unlock()
	if err := check(); err != nil {
		t.Fatalf("new snapshot did not see recovery: %v", err)
	}
	unblock()
	if err := <-first; !errors.Is(err, common.ErrPresenceUnverifiable) {
		t.Fatalf("superseded lookup became a verdict: %v", err)
	}
	if err := check(); err != nil {
		t.Fatalf("late result poisoned the new snapshot: %v", err)
	}
}

func TestCheckFileBackoffAndRecovery(t *testing.T) {
	var details atomic.Int32
	tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/torrents/mylist" {
			fmt.Fprint(w, `{"success":true,"data":[]}`)
			return
		}
		switch details.Add(1) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"success":true,"data":null}`)
		default:
			fmt.Fprint(w, `{"success":true,"data":{"id":42,"hash":"abc","download_present":true,"download_finished":true}}`)
		}
	})
	check := func() error { return tb.CheckFile(t.Context(), "abc", "torbox://42/7") }
	for range 8 {
		if err := check(); err == nil || errors.Is(err, customerror.HosterUnavailableError) {
			t.Fatalf("rate limit misclassified: %v", err)
		}
	}
	if details.Load() != 1 {
		t.Fatalf("retried during cooldown %d times", details.Load())
	}
	// Expire only the retry delay. No sleep or change to the provider fixture.
	snap := tb.availability.snapshot
	snap.mu.Lock()
	snap.items["42"] = availability{hash: "abc", retryAfter: time.Now().Add(-time.Second)}
	snap.mu.Unlock()
	if err := check(); !errors.Is(err, customerror.HosterUnavailableError) {
		t.Fatalf("confirmed absence = %v", err)
	}
	if err := check(); err != nil {
		t.Fatalf("recovery masked by cached absence: %v", err)
	}
	if details.Load() != 3 {
		t.Fatalf("exact lookups = %d", details.Load())
	}
}

func TestCheckFileRejectsPartialRefresh(t *testing.T) {
	var lists atomic.Int32
	tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/torrents/mylist" {
			t.Errorf("unexpected lookup %s", r.URL.Path)
		}
		n := lists.Add(1)
		if r.URL.Query().Get("offset") == "0" {
			fmt.Fprint(w, `{"success":true,"data":[{"id":42,"hash":"abc","download_present":true,"download_finished":true}]}`)
		} else if n == 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			fmt.Fprint(w, `{"success":true,"data":[]}`)
		}
	})
	check := func() error { return tb.CheckFile(t.Context(), "abc", "torbox://42/7") }
	expire := func() {
		tb.availability.mu.Lock()
		tb.availability.expires = time.Time{}
		tb.availability.mu.Unlock()
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	expire()
	for range 3 {
		if err := check(); err == nil || errors.Is(err, customerror.HosterUnavailableError) {
			t.Fatalf("partial refresh became a verdict: %v", err)
		}
	}
	if lists.Load() != 4 {
		t.Fatalf("retry storm: %d calls", lists.Load())
	}
	expire()
	if err := check(); err != nil {
		t.Fatalf("failed to recover after partial list: %v", err)
	}
}

func TestCheckFileRejectsAmbiguousIdentity(t *testing.T) {
	var details atomic.Int32
	tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/torrents/mylist" {
			if r.URL.Query().Get("offset") == "0" {
				fmt.Fprint(w, `{"success":true,"data":[{"id":42,"hash":"other","download_present":true,"download_finished":true}]}`)
			} else {
				fmt.Fprint(w, `{"success":true,"data":[]}`)
			}
			return
		}
		details.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"success":true,"data":null}`)
	})
	for _, link := range []string{"", "torbox://42", "torbox://42/", "torbox://0/1", "torbox://42/x", "torbox://42/1/2", "42"} {
		if err := tb.CheckFile(t.Context(), "abc", link); !errors.Is(err, common.ErrPresenceUnverifiable) {
			t.Fatalf("link %q: %v", link, err)
		}
	}
	if details.Load() != 1 {
		t.Fatalf("expected only a bare ID lookup, got %d", details.Load())
	}
}

func TestDownloadListRejectsUnusablePages(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pages, items int
		data         string
	}{
		{"page limit", 1, 2, `[{"id":1}]`},
		{"item limit", 2, 1, `[{"id":1},{"id":2}]`},
		{"duplicate", 3, 3, `[{"id":1}]`},
		{"invalid ID", 2, 2, `[{"id":0}]`},
		{"null", 2, 2, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newCachedCheckTorbox(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"success":true,"data":%s}`, tc.data)
			})
			if s, err := tb.loadDownloadPresentBoundedContext(t.Context(), tc.pages, tc.items); s != nil || err == nil {
				t.Fatalf("invalid snapshot accepted: %v, %v", s, err)
			}
		})
	}
}
