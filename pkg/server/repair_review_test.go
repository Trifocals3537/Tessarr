package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestListHealthIncludesIncompleteChecksOnRequest(t *testing.T) {
	cfg := useServerTestConfig(t, "127.0.0.1", false, &config.Auth{})
	cfg.DownloadFolder = t.TempDir()
	m := manager.New()
	t.Cleanup(func() { m.Stop(); logger.Close() })
	s := &Server{manager: m}
	for _, h := range []*storage.EntryHealth{
		{EntryName: "waiting", Status: storage.HealthUnknown, Dirty: true},
		{EntryName: "partial", Status: storage.HealthBroken, Dirty: true,
			BrokenFiles:      []storage.BrokenFile{{FileName: "one", ArrName: "Movies", ArrFileID: 1}},
			IncompleteReason: "check_timeout", IncompleteFiles: []string{"two"}},
		{EntryName: "unknown", Status: storage.HealthUnknown, Dirty: true, IncompleteFiles: []string{"a", "b"},
			IncompleteReason: "probe_timeout", IncompleteReasons: map[string]string{"b": "provider_probe_error"}},
	} {
		if err := m.Storage().SaveEntryHealth(h); err != nil {
			t.Fatal(err)
		}
	}
	list := func(query string) map[string]entryHealthResponse {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleListEntryHealth(w, httptest.NewRequest(http.MethodGet, "/api/repair/health?status=broken"+query, nil))
		var rows []entryHealthResponse
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		byName := make(map[string]entryHealthResponse)
		for _, row := range rows {
			if row.ReplacementRevision != "" {
				t.Fatal("incomplete check authorized replacement")
			}
			byName[row.EntryName] = row
		}
		return byName
	}
	if rows := list(""); len(rows) != 1 || rows["partial"].EntryHealth == nil || rows["partial"].IncompleteReason != "check_timeout" {
		t.Fatalf("broken-only list changed: %+v", rows)
	}
	if rows := list("&include_incomplete=true"); len(rows) != 2 || rows["unknown"].EntryHealth == nil || rows["unknown"].IncompleteReasons["b"] != "provider_probe_error" {
		t.Fatalf("wrong attention list: %+v", rows)
	}
}

func TestReviewEndpointRejectsStaleOrEmptyReplacements(t *testing.T) {
	cfg := useServerTestConfig(t, "127.0.0.1", false, &config.Auth{})
	cfg.DownloadFolder = t.TempDir()
	m := manager.New()
	t.Cleanup(func() { m.Stop(); logger.Close() })
	s := &Server{manager: m}
	h := &storage.EntryHealth{EntryName: "Example", OwnerInfoHash: "owner", Status: storage.HealthBroken,
		BrokenFiles: []storage.BrokenFile{{FileName: "movie.mkv", ArrName: "Movies", ArrFileID: 42}}}
	if err := m.Storage().SaveEntryHealth(h); err != nil {
		t.Fatal(err)
	}
	list := httptest.NewRecorder()
	s.handleListEntryHealth(list, httptest.NewRequest(http.MethodGet, "/api/repair/health?status=broken", nil))
	var rows []entryHealthResponse
	if err := json.Unmarshal(list.Body.Bytes(), &rows); err != nil || len(rows) != 1 ||
		rows[0].EntryName != h.EntryName || rows[0].ReplacementRevision == "" {
		t.Fatalf("missing review revision: %s", list.Body)
	}
	body, err := json.Marshal(map[string]any{"reviews": map[string]string{h.EntryName: rows[0].ReplacementRevision}})
	if err != nil {
		t.Fatal(err)
	}
	h.BrokenFiles[0].ArrFileID++
	if err := m.Storage().SaveEntryHealth(h); err != nil {
		t.Fatal(err)
	}
	for payload, want := range map[string]int{string(body): 409, "{}": 400, `{"reviews":null}`: 400, `{"names":[]}`: 400} {
		resp := httptest.NewRecorder()
		s.handleFixReviewed(resp, httptest.NewRequest(http.MethodPost, "/api/repair/fix/reviewed", strings.NewReader(payload)))
		if resp.Code != want {
			t.Fatalf("got %d, want %d: %s", resp.Code, want, resp.Body)
		}
	}
}
