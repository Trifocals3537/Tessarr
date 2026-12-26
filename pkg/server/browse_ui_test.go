package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/storage"
	"github.com/go-chi/chi/v5"
)

func TestBrowseCheckScope(t *testing.T) {
	h := &storage.EntryHealth{
		EntryName: "canonical", OwnerInfoHash: "owner", Protocol: config.ProtocolNZB,
		Status: storage.HealthBroken, LastCheckedAt: time.Now(), BrokenCount: 1, FileCount: 3,
		FailureReason: "private-diagnostic", BrokenFiles: []storage.BrokenFile{
			{FileName: "video", FileID: "first", Size: 10, InfoHash: "owner", TargetPath: "private-path"},
		},
	}
	calls := 0
	lookup := func(key string) (*storage.EntryHealth, error) {
		calls++
		if key != "folder" {
			t.Fatalf("unexpected health lookup %q", key)
		}
		return h, nil
	}
	group := []BrowseEntry{
		{Name: "folder", InfoHash: "owner", IsDir: true, Protocol: config.ProtocolNZB},
		{Name: "folder", InfoHash: "owner", IsDir: true, Protocol: config.ProtocolTorrent},
		{Name: "empty"},
	}
	addBrowseChecks(group, "", lookup)
	if group[0].Check == nil || group[0].Check.Entry != "canonical" || group[0].Check.FailedFile ||
		group[1].Check != nil || group[2].Check != nil {
		t.Fatalf("bad folder evidence %+v", group)
	}
	files := []BrowseEntry{
		{Name: "video", fileID: "first", Size: 10, InfoHash: "owner"},
		{Name: "video", fileID: "second", Size: 10, InfoHash: "owner"},
		{Name: "video", fileID: "first", Size: 11, InfoHash: "owner"},
		{Name: "other", fileID: "first", Size: 10, InfoHash: "owner"},
		{Name: "video", fileID: "first", Size: 10, InfoHash: "another"},
	}
	calls = 0
	addBrowseChecks(files, "folder", lookup)
	if calls != 1 || files[4].Check != nil {
		t.Fatal("expected one lookup and no cross-owner check")
	}
	for i, row := range files[:4] {
		if row.Check == nil || row.Check.FailedFile != (i == 0) || row.Check.Broken != 1 || row.Check.Files != 3 {
			t.Fatalf("bad file check %d: %+v", i, row.Check)
		}
	}
	raw, err := json.Marshal(files)
	if err != nil || strings.Contains(string(raw), "private-") || !strings.Contains(string(raw), `"status":"broken"`) {
		t.Fatalf("invalid browse summary: %s, %v", raw, err)
	}
	h.Dirty = true
	addBrowseChecks(files, "folder", lookup)
	if files[0].Check.Status != storage.HealthStale || files[0].Check.FailedFile {
		t.Fatal("dirty evidence shown as a current file failure")
	}
}

func TestBrowseEntryAndFileHandlers(t *testing.T) {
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
		id := "id-" + strings.ToLower(name)
		file := &storage.File{Name: "video.mkv", ID: "file-" + id, InfoHash: id, Size: 100}
		entry := &storage.Entry{Name: name, InfoHash: id, Protocol: config.ProtocolTorrent,
			State: storage.EntryStatePausedUP, IsComplete: true, Size: file.Size, SavePath: cfg.DownloadFolder,
			Files: map[string]*storage.File{file.Name: file}}
		if err := m.Storage().AddOrUpdate(entry); err != nil {
			t.Fatal(err)
		}
		item, err := m.Storage().ResolveHealthEntry(name, cfg.FolderNaming)
		if err != nil {
			t.Fatal(err)
		}
		current, err := m.Storage().GetEntryHealth(item.Name)
		if err != nil || current.OwnerInfoHash != id {
			t.Fatalf("unresolved entry: %+v %v", current, err)
		}
		check := &storage.EntryHealth{EntryName: item.Name, OwnerInfoHash: id, LastCheckedAt: time.Now(), DirtyRevision: current.DirtyRevision,
			Protocol: entry.Protocol, Status: storage.HealthBroken, FileCount: 1, BrokenCount: 1,
			BrokenFiles: []storage.BrokenFile{{FileName: file.Name, FileID: file.ID, InfoHash: id, Size: file.Size, Reason: "private-diagnostic"}}}
		if err := m.Storage().SaveEntryHealth(check); err != nil {
			t.Fatal(err)
		}
	}
	router := chi.NewRouter()
	router.Get("/{group}", s.handleBrowseGroup)
	router.Get("/{group}/{torrent}", s.handleBrowseTorrentFiles)
	get := func(path string) BrowseEntry {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var response BrowseResponse
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "private-diagnostic") {
			t.Fatalf("invalid response %d: %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Entries) != 1 {
			t.Fatalf("bad page: %s", rec.Body.String())
		}
		return response.Entries[0]
	}
	if row := get("/__all__?limit=1"); row.Check != nil {
		t.Fatal("health should be opt-in")
	}
	if row := get("/__all__?limit=1&page=2&include_health=1"); row.Name != "Beta" || row.Check == nil || row.Check.Entry != "Beta" || row.Check.Status != storage.HealthBroken || !row.CanDelete || row.Protocol != config.ProtocolTorrent {
		t.Fatalf("bad entry: %+v, %+v", row, row.Check)
	}
	if row := get("/__all__/Beta?include_health=1"); row.Check == nil || !row.Check.FailedFile || row.CanDelete || row.Path != "/__all__/Beta/video.mkv" {
		t.Fatalf("bad file: %+v, %+v", row, row.Check)
	}
}
