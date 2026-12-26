package manager

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/testutil/nntptest"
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
				if err := m.queue.DeleteNZBs([]string{entry.InfoHash}, "other", true); !errors.Is(err, ErrNZBDeleteConflict) {
					t.Fatalf("foreign category resumed a pending deletion: %v", err)
				}
			}
			if err := m.queue.DeleteNZBs([]string{entry.InfoHash}, entry.Category, true); err != nil {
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

func TestDeleteNZBKeepingFilesReleasesEmptyClaims(t *testing.T) {
	if nntptest.Isolate(t) {
		return
	}
	m := newNZBRecoveryNameTestManager(t)
	for _, tc := range []struct {
		name           string
		recover, media bool
	}{
		{"failed", false, false},
		{"interrupted", true, false},
		{"populated", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.name + ".nzb"
			entry := admitRecoveryNameNZB(t, m, name)
			entry.State = storage.EntryStateError
			if err := m.queue.Update(entry); err != nil {
				t.Fatal(err)
			}
			dir := entry.DownloadPath()
			media := filepath.Join(dir, "media.mkv")
			if tc.media {
				if err := os.WriteFile(media, []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			assertManagerFileContents(t, entry.Magnet, nntptest.NZB)
			if tc.recover {
				if _, err := m.storage.PrepareQueuedDeletionPreservingFiles(entry.InfoHash); err != nil {
					t.Fatal(err)
				}
				if residual, fatal := m.recoverQueuedDeletions(); residual != nil || fatal != nil {
					t.Fatalf("recover deletion: %v, %v", residual, fatal)
				}
			} else if err := m.queue.DeleteFailedNZBs("tv", false); err != nil {
				t.Fatal(err)
			}
			if _, err := m.queue.GetTorrent(entry.InfoHash); !storage.IsQueuedEntryNotFound(err) {
				t.Fatalf("job still present: %v", err)
			}
			if _, err := os.Lstat(entry.Magnet); !os.IsNotExist(err) {
				t.Fatalf("staged NZB still present: %v", err)
			}
			if tc.media {
				assertManagerFileContents(t, media, "original")
				return
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatalf("empty claim still present: %v", err)
			}
			retry := admitRecoveryNameNZB(t, m, name)
			if retry.InfoHash == entry.InfoHash || retry.DownloadPath() != dir {
				t.Fatal("same-name retry must get a fresh identity and reuse the empty output path")
			}
		})
	}
}

func TestNZBRemovalCannotAdoptReplacement(t *testing.T) {
	m, entry, _ := newNZBCompletionTestManager(t, config.DownloadActionDownload)
	entry.State = storage.EntryStateError
	if err := m.queue.Update(entry); err != nil {
		t.Fatal(err)
	}
	stale, err := m.queue.GetTorrent(entry.InfoHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.queue.DeleteNZBs([]string{entry.InfoHash}, "", false); err != nil {
		t.Fatal(err)
	}
	replacement := &storage.Entry{InfoHash: stale.InfoHash, Category: stale.Category, Protocol: config.ProtocolNZB, State: storage.EntryStateError}
	if err := m.queue.Add(replacement); err != nil {
		t.Fatal(err)
	}
	for _, job := range []nzbRemoval{
		{id: stale.InfoHash, category: stale.Category, incarnation: stale.QueueIncarnation},
		{id: stale.InfoHash, category: stale.Category, incarnation: stale.QueueIncarnation, failedOnly: true},
		{id: stale.InfoHash, syncOnly: true},
	} {
		if err := m.queue.deleteNZB(job, true); !errors.Is(err, ErrNZBDeleteConflict) {
			t.Fatalf("stale selection accepted a replacement: %v", err)
		}
	}
	if _, err := m.queue.GetTorrent(replacement.InfoHash); err != nil {
		t.Fatalf("replacement lost: %v", err)
	}
}
