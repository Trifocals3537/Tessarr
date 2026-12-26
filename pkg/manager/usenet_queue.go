package manager

import (
	"errors"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

var ErrNZBDeleteConflict = errors.New("job is not an NZB in the requested category")

// DeleteNZB removes one SABnzbd job. A client may send the same ID to both
// queue and history, so a missing record is a successful no-op.
func (q *Queue) DeleteNZB(id, category string, deleteFiles bool) error {
	return q.deleteNZB(id, category, deleteFiles, nil)
}

// DeleteFailedNZBs rechecks each failed job before removing it.
func (q *Queue) DeleteFailedNZBs(category string, deleteFiles bool) error {
	failed := q.ListFilterFunc(category, config.ProtocolNZB, storage.EntryStateError, nil)
	return q.deleteMatching(failed, func(entry *storage.Entry) error {
		return q.deleteNZB(entry.InfoHash, entry.Category, deleteFiles, entry)
	})
}

func (q *Queue) deleteNZB(id, category string, deleteFiles bool, failed *storage.Entry) error {
	// The queue is shared with torrents. Check ownership under the same gate
	// that cancels workers so a foreign job cannot even be interrupted.
	lease, err := q.lifecycle.beginDeleteChecked(id, func() error {
		entry, err := q.storage.GetQueued(id)
		if errors.Is(err, storage.ErrQueuedEntryDeleting) {
			// A retry may only resume cleanup of the original NZB.
			intent, loadErr := q.storage.CleanupIntent(id)
			if loadErr != nil {
				return loadErr
			}
			if intent == nil {
				return storage.ErrQueuedEntryNotFound
			}
			entry = intent.Entry
		} else if err != nil {
			return err
		}
		if entry == nil || !entry.IsNZB() || (category != "" && entry.Category != category) {
			return ErrNZBDeleteConflict
		}
		if failed != nil && (entry.QueueIncarnation != failed.QueueIncarnation || entry.State != storage.EntryStateError) {
			return errors.New("failed NZB changed during cleanup")
		}
		return nil
	})
	if storage.IsQueuedEntryNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = q.deleteUnderLease(lease, id, nil, deleteFiles, func() (*storage.QueueDeletionIntent, error) {
		if !deleteFiles {
			return q.storage.PrepareQueuedDeletionPreservingFiles(id)
		}
		return q.storage.PrepareQueuedDeletion(id, false)
	})
	return err
}
