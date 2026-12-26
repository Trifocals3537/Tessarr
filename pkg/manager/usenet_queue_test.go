package manager

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestDeleteNZBRespectsDurableKeepFiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		preserve bool
	}{
		{"remove owned download", false},
		{"retry after keep-files intent", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, entry, _ := newNZBCompletionTestManager(t, config.DownloadActionDownload)
			dir, _, err := claimUsenetEntryDirectory(m.config.DownloadFolder, entry)
			if err != nil {
				t.Fatal(err)
			}
			media := filepath.Join(dir, "demo.mkv")
			if err := os.WriteFile(media, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.preserve {
				if _, err := m.storage.PrepareQueuedDeletionPreservingFiles(entry.InfoHash); err != nil {
					t.Fatal(err)
				}
				if err := m.queue.DeleteNZB(entry.InfoHash, "other", true); !errors.Is(err, ErrNZBDeleteConflict) {
					t.Fatalf("foreign category resumed a pending deletion: %v", err)
				}
			}
			if err := m.queue.DeleteNZB(entry.InfoHash, entry.Category, true); err != nil {
				t.Fatal(err)
			}
			if intent, err := m.storage.CleanupIntent(entry.InfoHash); err != nil || intent != nil {
				t.Fatalf("unfinished deletion: %v", err)
			}
			if tc.preserve {
				assertManagerFileContents(t, media, "original")
			} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("download directory still present: %v", err)
			}
		})
	}
}

func TestFailedNZBScanCannotRemoveReplacement(t *testing.T) {
	m, entry, _ := newNZBCompletionTestManager(t, config.DownloadActionDownload)
	entry.State = storage.EntryStateError
	if err := m.queue.Update(entry); err != nil {
		t.Fatal(err)
	}
	stale, err := m.queue.GetTorrent(entry.InfoHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.queue.DeleteNZB(entry.InfoHash, "", false); err != nil {
		t.Fatal(err)
	}
	replacement := &storage.Entry{InfoHash: stale.InfoHash, Category: stale.Category, Protocol: config.ProtocolNZB, State: storage.EntryStateError}
	if err := m.queue.Add(replacement); err != nil {
		t.Fatal(err)
	}
	if err := m.queue.deleteNZB(stale.InfoHash, stale.Category, true, stale); err == nil {
		t.Fatal("stale failed-job scan accepted a new queue entry")
	}
	if _, err := m.queue.GetTorrent(replacement.InfoHash); err != nil {
		t.Fatalf("replacement lost: %v", err)
	}
}
