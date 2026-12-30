package manager

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestHealthDeadlinePreservesConfirmedFilesAcrossRetries(t *testing.T) {
	r, _, item := newEvidenceRepair(t, 3)
	const bad, slow = "video-000.mkv", "video-002.mkv"
	var failures, successes, retries atomic.Int32
	r.manager.clients.Store("primary", &healthEvidenceClient{check: func(ctx context.Context, name string) error {
		switch name {
		case bad:
			failures.Add(1)
			return customerror.HosterUnavailableError
		case slow:
			switch retries.Add(1) {
			case 1:
				<-ctx.Done()
				// Even a definitive answer arriving after cancellation is too late.
				return customerror.HosterUnavailableError
			case 2:
				return context.DeadlineExceeded
			}
		default:
			successes.Add(1)
		}
		return nil
	}})
	for pass := 1; pass <= 3; pass++ {
		r = NewRepair(r.manager)
		r.eventProbeTimeout = time.Second
		outcome := r.processDirtyEvent(t.Context(), item.Name)
		h, err := r.manager.storage.GetEntryHealth(item.Name)
		if err != nil || h == nil {
			t.Fatalf("pass %d: missing health: %v", pass, err)
		}
		if h.Status != storage.HealthBroken || h.BrokenCount != 1 || h.BrokenFiles[0].FileName != bad || h.BrokenFiles[0].Reason != "hoster_unavailable" {
			t.Fatalf("pass %d: lost confirmed failure or accepted late result: %+v", pass, h)
		}
		if pass < 3 {
			want := []string{"check_timeout", "probe_timeout"}[pass-1]
			if outcome != repairEventIncomplete || !h.Dirty || !slices.Equal(h.IncompleteFiles, []string{slow}) || h.ProbeProgress == nil {
				t.Fatalf("pass %d: partial check treated as complete: %+v", pass, h)
			}
			if h.IncompleteReason != want || len(h.ProbeProgress.Confirmed) != 1 || h.ProbeProgress.Confirmed[bad].Reason != "hoster_unavailable" || len(h.ProbeProgress.Verified) != 1 {
				t.Fatalf("pass %d: wrong cause or cached an unfinished file: %+v, %+v", pass, h, h.ProbeProgress)
			}
			h.BrokenFiles[0].ArrName, h.BrokenFiles[0].ArrFileID = "test", 1
			if ReplacementRevision(h) != "" {
				t.Fatal("partial check authorized replacement")
			}
		} else if outcome != repairEventBroken || h.Dirty || h.ProbeProgress != nil || len(h.IncompleteFiles) != 0 || h.IncompleteReason != "" || h.IncompleteReasons != nil {
			t.Fatalf("resume did not finish: %+v", h)
		}
		if failures.Load() != 1 || successes.Load() != 1 || retries.Load() != int32(pass) {
			t.Fatalf("pass %d: unexpected probes bad=%d good=%d slow=%d", pass, failures.Load(), successes.Load(), retries.Load())
		}
	}
}

func TestHealthConfirmedFailureMustStillMatch(t *testing.T) {
	for _, change := range []string{"revision", "account", "scope", "age", "repair"} {
		t.Run(change, func(t *testing.T) {
			r, e, item := newEvidenceRepair(t, 2)
			s := r.manager.storage
			r.manager.clients.Store("primary", &healthEvidenceClient{check: func(_ context.Context, name string) error {
				if name == "video-000.mkv" {
					return customerror.HosterUnavailableError
				}
				return context.DeadlineExceeded
			}})
			probe := func(opts RepairRunOptions, fix bool) *storage.EntryHealth {
				return r.probeEntry(t.Context(), "test", &candidate{name: item.Name}, newHealCache(), opts, fix)
			}
			h := probe(RepairRunOptions{}, false)
			if h == nil || !h.Dirty || h.ProbeProgress == nil || len(h.ProbeProgress.Confirmed) != 1 {
				t.Fatalf("missing partial failure: %+v", h)
			}
			var calls atomic.Int32
			client := &healthEvidenceClient{check: func(context.Context, string) error { calls.Add(1); return nil }}
			opts := RepairRunOptions{}
			switch change {
			case "revision":
				if err := s.MarkEntryDirtyChecked(item.Name, e.Protocol, "entry_item_changed"); err != nil {
					t.Fatal(err)
				}
				dirty, err := s.GetEntryHealth(item.Name)
				if err != nil || dirty.ProbeProgress != nil || dirty.IncompleteReason != "" || dirty.IncompleteFiles != nil {
					t.Fatalf("new signal retained stale progress: %+v, %v", dirty, err)
				}
			case "account":
				client.apiKey = "different-account"
			case "scope":
				opts.ProtocolScope = "torrent"
				if r.effectiveProtocolScope(opts) == r.effectiveProtocolScope(RepairRunOptions{}) {
					opts.ProtocolScope = "all"
				}
			case "age":
				h.ProbeProgress.StartedAt = time.Now().Add(-25 * time.Hour)
				if err := s.SaveEntryHealth(h); err != nil {
					t.Fatal(err)
				}
			}
			r.manager.clients.Store("primary", client)
			h = probe(opts, change == "repair")
			if h == nil || h.Dirty || h.Status != storage.HealthHealthy || h.BrokenCount != 0 || calls.Load() != 2 {
				t.Fatalf("stale failure reused: %+v, calls=%d", h, calls.Load())
			}
		})
	}
}

func TestHealthRetryRetainsLaterFailureWhenEarlierFilesCancel(t *testing.T) {
	r, _, item := newEvidenceRepair(t, 5)
	const last = "video-004.mkv"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var retry atomic.Bool
	var confirmed atomic.Int32
	r.manager.clients.Store("primary", &healthEvidenceClient{check: func(_ context.Context, name string) error {
		if name == last {
			confirmed.Add(1)
			return customerror.HosterUnavailableError
		}
		if retry.Load() {
			cancel()
			return nil
		}
		return errors.New("temporary failure")
	}})
	for range 2 {
		h := r.probeEntry(ctx, "test", &candidate{name: item.Name}, newHealCache(), RepairRunOptions{}, false)
		if h == nil || !h.Dirty || h.BrokenCount != 1 || h.BrokenFiles[0].FileName != last || len(h.IncompleteFiles) != 4 || confirmed.Load() != 1 {
			t.Fatalf("late file lost on retry: %+v", h)
		}
		if retry.Load() && h.IncompleteReason != "check_cancelled" {
			t.Fatalf("wrong interruption: %+v", h)
		}
		retry.Store(true)
	}
}

func TestHealthIncompleteReasonsAreClassifiedAndCleared(t *testing.T) {
	r, _, item := newEvidenceRepair(t, 2)
	r.manager.clients.Store("primary", &healthEvidenceClient{check: func(_ context.Context, name string) error {
		if name == "video-000.mkv" {
			return context.DeadlineExceeded
		}
		return errors.New("provider details must stay private")
	}})
	probe := func() *storage.EntryHealth {
		return r.probeEntry(t.Context(), "test", &candidate{name: item.Name}, newHealCache(), RepairRunOptions{}, false)
	}
	h := probe()
	if h == nil || !h.Dirty || h.Status != storage.HealthUnknown || h.IncompleteReason != "probe_timeout" ||
		len(h.IncompleteReasons) != 1 || h.IncompleteReasons["video-001.mkv"] != "provider_probe_error" {
		t.Fatalf("wrong diagnostics: %+v", h)
	}
	r.manager.clients.Store("primary", &healthEvidenceClient{check: func(context.Context, string) error { return nil }})
	h = probe()
	if h == nil || h.Status != storage.HealthHealthy || h.IncompleteReason != "" || h.IncompleteReasons != nil || h.IncompleteFiles != nil {
		t.Fatalf("stale diagnostics: %+v", h)
	}
}
