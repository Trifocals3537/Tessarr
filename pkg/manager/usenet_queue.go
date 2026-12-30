package manager

import (
	"errors"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

var ErrNZBDeleteConflict = errors.New("NZB ownership or queue state does not match the removal request")

// Keep a compact identity for each selected job. A batch may contain large
// season packs, so avoid retaining every file list while checking the IDs.
type nzbRemoval struct {
	id, category, incarnation string
	failedOnly, syncOnly      bool
}

// DeleteNZBs validates the entire selection before cancelling any work. A
// second call for the same ID in history is an idempotent miss.
func (q *Queue) DeleteNZBs(ids []string, category string, deleteFiles bool) error {
	if len(ids) == 0 || (len(ids) > 1 && category == "") {
		return ErrNZBDeleteConflict
	}
	var selected []nzbRemoval
	for _, id := range ids {
		job, err := q.lookupNZB(id, category, false)
		if storage.IsQueuedEntryNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		selected = append(selected, job)
	}
	for _, job := range selected {
		if err := q.deleteNZB(job, deleteFiles); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFailedNZBs rechecks each failed job before removing it.
func (q *Queue) DeleteFailedNZBs(category string, deleteFiles bool) error {
	if category == "" {
		return ErrNZBDeleteConflict
	}
	failed := q.ListFilterFunc(category, config.ProtocolNZB, storage.EntryStateError, nil)
	return q.deleteMatching(failed, func(entry *storage.Entry) error {
		return q.deleteNZB(nzbRemoval{
			id: entry.InfoHash, category: category, incarnation: entry.QueueIncarnation, failedOnly: true,
		}, deleteFiles)
	})
}

func (q *Queue) lookupNZB(id, category string, failedOnly bool) (nzbRemoval, error) {
	entry, syncOnly, err := q.storage.QueueDeletionTarget(id)
	if err != nil {
		return nzbRemoval{}, err
	}
	if syncOnly {
		return nzbRemoval{id: normalizeQueueEntryKey(id), syncOnly: true}, nil
	}
	if entry == nil || !entry.IsNZB() || (category != "" && entry.Category != category) ||
		(failedOnly && entry.State != storage.EntryStateError) {
		return nzbRemoval{}, ErrNZBDeleteConflict
	}
	return nzbRemoval{
		id: entry.InfoHash, category: entry.Category, incarnation: entry.QueueIncarnation, failedOnly: failedOnly,
	}, nil
}

func (q *Queue) deleteNZB(job nzbRemoval, deleteFiles bool) error {
	id := job.id
	// Recheck the exact incarnation under the gate before cancelling workers.
	lease, err := q.lifecycle.beginDeleteChecked(id, func() error {
		current, err := q.lookupNZB(id, job.category, job.failedOnly)
		if err != nil {
			return err
		}
		// A sync-only retry must never adopt a replacement with the same ID.
		if current != job {
			return ErrNZBDeleteConflict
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
