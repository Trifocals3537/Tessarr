package storage_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestNZBRemovalRetriesMissingIntent(t *testing.T) {
	previous := config.GetMainPath()
	config.Reset()
	if err := config.SetConfigPath(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		config.Reset()
		if err := config.SetConfigPath(previous); err != nil {
			t.Error(err)
		}
	})
	root := t.TempDir()
	config.Get().DownloadFolder = root
	m := manager.New()
	t.Cleanup(func() {
		if err := m.Stop(); err != nil {
			t.Error(err)
		}
		if err := logger.Close(); err != nil {
			t.Error(err)
		}
	})
	q, store := m.Queue(), m.Storage()
	add := func(t *testing.T, id string, protocol config.Protocol) *storage.Entry {
		t.Helper()
		entry := &storage.Entry{
			InfoHash: id, Protocol: protocol, State: storage.EntryStateError,
			Name: "Fixture", Category: "tv", SavePath: filepath.Join(root, "tv"),
		}
		if err := q.Add(entry); err != nil {
			t.Fatal(err)
		}
		return entry
	}
	for _, tc := range []struct {
		name, id    string
		rowSurvives bool
	}{
		{"initial write", "11111111-1111-4111-8111-111111111111", true},
		{"final sync", "22222222-2222-4222-8222-222222222222", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := add(t, tc.id, config.ProtocolNZB)
			remove := func() error { return q.DeleteNZBs([]string{tc.id}, "tv", false) }
			failure := errors.New("intent sync failed")
			store.SetQueueIntentSyncForTest(func() error { return failure })
			defer store.SetQueueIntentSyncForTest(nil)
			if tc.rowSurvives {
				if err := store.DropQueueIntentForTest(tc.id); err != nil {
					t.Fatal(err)
				}
				if err := q.DeleteNZBs([]string{tc.id}, "movies", true); !errors.Is(err, manager.ErrNZBDeleteConflict) {
					t.Fatalf("foreign category accepted a hidden row: %v", err)
				}
			} else if err := remove(); !errors.Is(err, failure) {
				t.Fatalf("expected failed completion sync: %v", err)
			}
			if err := remove(); !errors.Is(err, failure) {
				t.Fatalf("retry bypassed pending sync: %v", err)
			}
			if err := q.Add(&storage.Entry{InfoHash: tc.id}); !errors.Is(err, storage.ErrQueuedEntryDeleting) {
				t.Fatalf("key reopened before sync: %v", err)
			}
			store.SetQueueIntentSyncForTest(nil)
			if err := remove(); err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetQueued(tc.id); !storage.IsQueuedEntryNotFound(err) || errors.Is(err, storage.ErrQueuedEntryDeleting) {
				t.Fatalf("retry did not retire and reopen the key: %v", err)
			}
			replacement := add(t, tc.id, config.ProtocolNZB)
			if replacement.QueueIncarnation == original.QueueIncarnation {
				t.Fatal("replacement reused the retired incarnation")
			}
			if err := q.Update(original); !errors.Is(err, manager.ErrStaleQueueGeneration) {
				t.Fatalf("old worker could update the replacement: %v", err)
			}
		})
	}
	t.Run("batch with hidden torrent", func(t *testing.T) {
		nzb := add(t, "33333333-3333-4333-8333-333333333333", config.ProtocolNZB)
		torrent := add(t, "other", config.ProtocolTorrent)
		if err := store.DropQueueIntentForTest(torrent.InfoHash); err != nil {
			t.Fatal(err)
		}
		if err := q.DeleteNZBs([]string{nzb.InfoHash, torrent.InfoHash}, "tv", true); !errors.Is(err, manager.ErrNZBDeleteConflict) {
			t.Fatalf("accepted batch with a hidden torrent: %v", err)
		}
		if _, err := q.GetTorrent(nzb.InfoHash); err != nil {
			t.Fatalf("rejected batch changed first job: %v", err)
		}
		if _, err := store.GetQueued(torrent.InfoHash); !errors.Is(err, storage.ErrQueuedEntryDeleting) {
			t.Fatalf("rejected batch reopened foreign key: %v", err)
		}
	})
}
