package server

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestQueueOnlyReturnsRequestedPageChecks(t *testing.T) {
	old := config.GetMainPath()
	config.SetConfigPath(t.TempDir())
	t.Cleanup(func() { config.SetConfigPath(old) })
	cfg := config.Get()
	cfg.DownloadFolder = t.TempDir()
	cfg.FolderNaming = config.WebDavUseFileName
	cfg.Debrids = nil
	m := manager.New()
	t.Cleanup(func() { m.Stop(); logger.Close() })
	s := &Server{manager: m}
	for _, name := range []string{"Alpha", "Beta"} {
		entry := &storage.Entry{
			Name: name, InfoHash: "id-" + strings.ToLower(name), Protocol: config.ProtocolTorrent,
			State: storage.EntryStatePausedUP, IsComplete: true, SavePath: cfg.DownloadFolder,
		}
		if err := m.Queue().Add(entry); err != nil {
			t.Fatal(err)
		}
		if err := m.Storage().SaveEntryHealth(&storage.EntryHealth{
			EntryName: name, OwnerInfoHash: entry.InfoHash, LastCheckedAt: time.Now(),
			Status: storage.HealthBroken, FailureReason: "private-diagnostic",
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(query string) map[string]queueFileCheck {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/torrents?limit=1&sort_by=name&sort_order=asc"+query, nil)
		s.handleGetTorrents(rec, req)
		var response struct {
			Checks map[string]queueFileCheck `json:"file_checks"`
		}
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "private-diagnostic") {
			t.Fatalf("unexpected queue response %s", rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Checks
	}
	if get("") != nil {
		t.Fatal("unexpected health checks without opt-in")
	}
	checks := get("&include_health=1&page=2")
	if len(checks) != 1 || checks["id-beta"].Entry != "Beta" || checks["id-beta"].Status != storage.HealthBroken || checks["id-beta"].LastCheckedAt.IsZero() {
		t.Fatalf("wrong page checks: %+v", checks)
	}
}

func TestQueueFileChecks(t *testing.T) {
	last := time.Now().Add(-time.Hour)
	page := []*storage.Entry{
		{Name: "shared", InfoHash: "one", Protocol: config.ProtocolNZB, State: storage.EntryStatePausedUP},
		{Name: "shared", InfoHash: "two", Protocol: config.ProtocolNZB, State: storage.EntryStatePausedUP},
		{Name: "active", InfoHash: "three", State: storage.EntryStateDownloading},
	}
	for _, tc := range []struct {
		name   string
		change func(*storage.EntryHealth)
		want   storage.HealthStatus
	}{
		{"matching owner", func(*storage.EntryHealth) {}, storage.HealthHealthy},
		{"failed check", func(h *storage.EntryHealth) { h.Status = storage.HealthBroken }, storage.HealthBroken},
		{"superseded", func(h *storage.EntryHealth) { h.Dirty = true }, storage.HealthStale},
		{"overdue", func(h *storage.EntryHealth) { h.NextCheckDueAt = last }, storage.HealthStale},
		{"undated", func(h *storage.EntryHealth) { h.LastCheckedAt = time.Time{} }, storage.HealthStale},
		{"no owner", func(h *storage.EntryHealth) { h.OwnerInfoHash = "" }, ""},
		{"mixed protocol", func(h *storage.EntryHealth) { h.Protocol = config.ProtocolTorrent }, ""},
		{"cleared", func(h *storage.EntryHealth) { h.Cleared = true }, ""},
		{"archived", func(h *storage.EntryHealth) { h.Archived = true }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := queueFileChecks(page, config.WebDavUseFileName, func(name string) (*storage.EntryHealth, error) {
				if name != "shared" {
					t.Fatalf("unexpected health lookup %q", name)
				}
				h := &storage.EntryHealth{EntryName: name, OwnerInfoHash: "one", Protocol: config.ProtocolNZB,
					Status: storage.HealthHealthy, LastCheckedAt: last}
				tc.change(h)
				return h, nil
			})
			if got["one"].Status != tc.want || len(got) > 1 || (tc.want == "" && len(got) != 0) {
				t.Fatalf("wrong evidence for shared name: %+v", got)
			}
		})
	}
	got := queueFileChecks(page[:1], config.WebdavUseHash, func(name string) (*storage.EntryHealth, error) {
		if name != "one" {
			t.Fatalf("wrong lookup key %q", name)
		}
		return nil, errors.New("unavailable")
	})
	if len(got) != 0 {
		t.Fatalf("failed lookup returned %+v", got)
	}
}

func TestQueueSortDeterministicTies(t *testing.T) {
	a := &storage.Entry{InfoHash: "a", Name: "a", Progress: 1}
	b := &storage.Entry{InfoHash: "b", Name: "A", Progress: 1}
	c := &storage.Entry{InfoHash: "c", Name: "z", Progress: 0.25}
	rows := []*storage.Entry{b, c, a}
	sortQueuedTorrents(rows, "progress", "desc")
	if !slices.Equal(rows, []*storage.Entry{a, b, c}) {
		t.Fatal("unstable progress sort")
	}
	slices.Reverse(rows)
	sortQueuedTorrents(rows, "name", "asc")
	if !slices.Equal(rows, []*storage.Entry{a, b, c}) {
		t.Fatal("unstable case-insensitive name sort")
	}
}
