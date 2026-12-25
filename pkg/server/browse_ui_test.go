package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/pkg/storage"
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
