package manager

import (
	"context"
	"errors"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestFixReviewedOnlyReplacesTheConfirmedSnapshot(t *testing.T) {
	r, fake, job, _ := newRecoveryFixture(t)
	bf := job.Original
	h := &storage.EntryHealth{EntryName: bf.EntryName, OwnerInfoHash: bf.InfoHash, Status: storage.HealthBroken,
		Fingerprint: "first", BrokenFiles: []storage.BrokenFile{bf}}
	save := func() string {
		t.Helper()
		if err := r.manager.storage.SaveEntryHealth(h); err != nil {
			t.Fatal(err)
		}
		return ReplacementRevision(h)
	}
	revision := save()
	for _, review := range []map[string]string{nil, {}, {"": revision}, {bf.EntryName: ""}} {
		if _, err := r.FixReviewed(t.Context(), review); err == nil {
			t.Fatal("empty review accepted")
		}
	}
	// Another probe discovers a second file after the confirmation opened.
	other := bf
	other.ArrFileID++
	h.BrokenFiles = append(h.BrokenFiles, other)
	save()
	if _, err := r.FixReviewed(t.Context(), map[string]string{bf.EntryName: revision}); !errors.Is(err, ErrReplacementChanged) {
		t.Fatalf("changed files accepted: %v", err)
	}
	h.BrokenFiles = h.BrokenFiles[:1]
	revision = save()
	if _, err := r.FixReviewed(t.Context(), map[string]string{bf.EntryName: revision, "gone": revision}); !errors.Is(err, ErrReplacementChanged) {
		t.Fatalf("partial selection accepted: %v", err)
	}
	if fake.requests != 0 {
		t.Fatal("stale review reached Arr")
	}
	// A pending recovery for another file under this same name is outside
	// the review. It must not be resumed by the reviewed operation.
	unrelated := &storage.RepairRecovery{ID: recoveryID(other), Original: other, State: storage.RecoveryPending, EndpointBinding: job.EndpointBinding}
	if err := r.manager.storage.SaveRepairRecovery(unrelated); err != nil {
		t.Fatal(err)
	}
	run, err := r.FixReviewed(t.Context(), map[string]string{bf.EntryName: revision})
	if err != nil {
		t.Fatal(err)
	}
	r.runWG.Wait()
	if run.Stats.Candidates != 1 || fake.deletes != 1 || fake.searches != 1 {
		t.Fatalf("candidates=%d deletes=%d searches=%d", run.Stats.Candidates, fake.deletes, fake.searches)
	}
	if got, err := r.manager.storage.GetRepairRecovery(unrelated.ID); err != nil || got == nil || got.LastRunID != "" {
		t.Fatalf("unreviewed recovery changed: %+v %v", got, err)
	}
}

func TestDetectOnlyRecheckKeepsOnlyMatchingArrLinks(t *testing.T) {
	r, e, item := newEvidenceRepair(t, 2)
	r.manager.clients.Store("primary", &healthEvidenceClient{check: func(context.Context, string) error {
		return customerror.HosterUnavailableError
	}})
	h := r.probeEntry(t.Context(), "initial", &candidate{name: item.Name}, newHealCache(), RepairRunOptions{}, false)
	if h == nil || h.Dirty || len(h.BrokenFiles) != 2 {
		t.Fatalf("expected two broken files: %+v", h)
	}
	for i := range h.BrokenFiles {
		file := &h.BrokenFiles[i]
		file.ArrName, file.ArrKind, file.ArrFileID, file.MediaID = "Movies", storage.ArrKindRadarr, i+10, i+1
		file.SourcePath, file.Reason = "/movies/"+file.FileName, "old diagnosis"
	}
	h.OwnerInfoHash = e.InfoHash
	// The entry fingerprint does not include the file ID. Never reuse a
	// link if that ID has changed, even when the rest of the entry matches.
	h.BrokenFiles[1].FileID = "retired-file"
	if err := r.manager.storage.SaveEntryHealth(h); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RecheckEntry(t.Context(), item.Name, false); err != nil {
		t.Fatal(err)
	}
	r.runWG.Wait()
	got, err := r.manager.storage.GetEntryHealth(item.Name)
	if err != nil || got == nil || len(got.BrokenFiles) != 2 || got.Dirty {
		t.Fatalf("unexpected recheck result: %+v %v", got, err)
	}
	first, second := got.BrokenFiles[0], got.BrokenFiles[1]
	if first.ArrName != "Movies" || first.ArrFileID != 10 || first.MediaID != 1 || first.Reason != "hoster_unavailable" ||
		first.SourcePath != h.BrokenFiles[0].SourcePath || second.ArrFileID != 0 || second.ArrName != "" {
		t.Fatalf("wrong Arr links after recheck: %+v", got.BrokenFiles)
	}
}
