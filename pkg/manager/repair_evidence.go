package manager

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/internal/nntp"
	"github.com/Trifocals3537/tessarr/pkg/manager/link"
	"github.com/Trifocals3537/tessarr/pkg/storage"
	"golang.org/x/sync/errgroup"
)

// Only the owner's configured derived folder can replace an absent runtime
// name. Case folding or extension stripping alone is never identity proof.
func (r *Repair) resolveHealthCandidate(c *candidate) error {
	return r.resolveHealthCandidateUsingNaming(c, config.Get().FolderNaming)
}

func (r *Repair) resolveHealthCandidateUsingNaming(c *candidate, naming config.WebDavFolderNaming) error {
	item, err := r.manager.storage.ResolveHealthEntry(c.name, naming)
	if err != nil {
		return err
	}
	c.name, c.item = item.Name, item
	return nil
}

func (r *Repair) fileProbeFingerprint(item *storage.EntryItem, name string) (string, error) {
	f := item.Files[name]
	if f == nil {
		return "", errors.New("missing file")
	}
	e, err := r.manager.GetEntry(f.InfoHash)
	if err != nil {
		return "", err
	}
	if e == nil {
		return "", errors.New("entry not found")
	}
	var target [sha256.Size]byte
	meta := ""
	if e.IsNZB() {
		if r.manager.usenet == nil {
			return "", errors.New("usenet unavailable")
		}
		meta, err = r.manager.usenet.FileRepairFingerprint(e.InfoHash, name)
		if err != nil {
			return "", err
		}
	} else {
		if r.manager.ProviderClient(e.ActiveProvider) == nil {
			return "", errors.New("active provider source unavailable")
		}
		target, err = importReadinessTargetFingerprint(e)
		if err != nil {
			return "", err
		}
		// A resumed range may have used any completed failover placement.
		// Bind its proof to all current accounts, including credential changes
		// that do not mutate the entry or increment its dirty revision.
		accounts := make(map[string]string, len(e.Providers))
		for provider := range e.Providers {
			accounts[provider] = "unavailable"
			if r.manager.clients != nil {
				if client := r.manager.ProviderClient(provider); client != nil {
					accounts[provider] = submissionAccount(client.Config())
				}
			}
		}
		accountData, err := json.Marshal(accounts)
		if err != nil {
			return "", err
		}
		meta = string(accountData)
	}
	h := sha256.Sum256([]byte(hex.EncodeToString(target[:]) + "\x00" + meta + "\x00" + storage.EntryItemRepairFingerprint(&storage.EntryItem{Files: map[string]*storage.File{name: f}})))
	return hex.EncodeToString(h[:]), nil
}

// Failed ranges are independent of availability. Legacy read-failure rows
// without ranges remain incomplete until explicit evidence is supplied.
func failedRangesFor(h *storage.EntryHealth, item *storage.EntryItem) (map[string][]storage.FailedReadRange, error) {
	out := make(map[string][]storage.FailedReadRange)
	if h.FailedReadsIncomplete || (h.Dirty && strings.HasPrefix(h.DirtyReason, "read_failure") && len(h.FailedReads) == 0) {
		if len(h.FailedReads) > 0 {
			return out, errors.New("failed_range_evidence_incomplete")
		}
		return out, errors.New("failed_range_evidence_unavailable")
	}
	for _, failed := range h.FailedReads {
		f := item.Files[failed.FileName]
		if f == nil || f.Deleted || f.InfoHash != failed.InfoHash || failed.FileID != "" && failed.FileID != f.ID || failed.Offset < 0 || failed.Length <= 0 || failed.Offset > f.Size || failed.Length > f.Size-failed.Offset {
			return out, errors.New("failed_range_identity_changed")
		}
		out[failed.FileName] = append(out[failed.FileName], failed)
	}
	return out, nil
}

// Keep raw provider errors (including URLs) out of persisted diagnostics.
func probeErrorReason(err error, fallback string) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "probe_timeout"
	case errors.Is(err, context.Canceled):
		return "probe_cancelled"
	default:
		return fallback
	}
}

func checkInterruption(ctx context.Context) string {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return "check_timeout"
	case context.Canceled:
		return "check_cancelled"
	}
	return ""
}

func (r *Repair) resumeFile(item *storage.EntryItem, name string, progress *storage.HealthProbeProgress) (fileResult, bool) {
	fingerprint := progress.Verified[name]
	failure, broken := progress.Confirmed[name]
	if broken {
		fingerprint = failure.Fingerprint
	}
	if fingerprint == "" || (broken && failure.Reason == "") {
		return fileResult{}, false
	}
	current, err := r.fileProbeFingerprint(item, name)
	if err != nil || current != fingerprint {
		return fileResult{}, false
	}
	file := item.Files[name]
	entry, err := r.manager.GetEntry(file.InfoHash)
	if err != nil || entry == nil {
		return fileResult{}, false
	}
	return fileResult{name: name, infoHash: file.InfoHash, protocol: entry.Protocol,
		healthy: !broken, broken: broken, reason: failure.Reason, sourceFingerprint: current}, true
}

func (r *Repair) probeFilesWithEvidence(ctx context.Context, c *candidate, h *storage.EntryHealth, names []string, opts RepairRunOptions) []fileResult {
	ranges, evidenceErr := failedRangesFor(h, c.item)
	// Probe the exact failures before unrelated files on large packs.
	sort.SliceStable(names, func(i, j int) bool {
		return len(ranges[names[i]]) > 0 && len(ranges[names[j]]) == 0
	})
	fingerprint := storage.EntryItemRepairFingerprint(c.item)
	mode := fmt.Sprintf("v2:content=true:unrestrict=%t:scope=%s", opts.UnrestrictLink, r.effectiveProtocolScope(opts))
	p := h.ProbeProgress
	if p == nil || p.Revision != h.DirtyRevision || p.Fingerprint != fingerprint || p.Mode != mode || p.StartedAt.IsZero() || time.Since(p.StartedAt) > 24*time.Hour {
		p = &storage.HealthProbeProgress{Revision: h.DirtyRevision, Fingerprint: fingerprint, Mode: mode, StartedAt: time.Now()}
		h.ProbeProgress = p
	}
	if p.Verified == nil {
		p.Verified = make(map[string]string)
	}
	if p.Confirmed == nil {
		p.Confirmed = make(map[string]storage.HealthProbeFailure)
	}

	// Restore all valid verdicts before a slow sibling can exhaust the budget.
	// A cache hit needs neither a provider request nor another storage sync.
	results := make([]fileResult, len(names))
	for i, name := range names {
		if evidenceErr == nil {
			if res, ok := r.resumeFile(c.item, name, p); ok {
				results[i] = res
				continue
			}
		}
		delete(p.Verified, name)
		delete(p.Confirmed, name)
		results[i].name = name
	}

	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(repairFilesPerEntry)
	opts.VerifyContent = true // Always validate supported NZB heads on a recheck.
	for i, name := range names {
		if gctx.Err() != nil {
			break
		}
		if results[i].healthy || results[i].broken {
			continue
		}
		g.Go(func() error {
			if gctx.Err() != nil {
				return nil
			}
			before, err := r.fileProbeFingerprint(c.item, name)
			res := r.probeFile(gctx, c.item, name, opts)
			checkKnownRange := res.healthy || (res.protocol == config.ProtocolTorrent && !res.broken &&
				(res.reason == "provider_check_unsupported" || res.reason == "provider_probe_error" || res.reason == "unrestrict_link_error" || res.reason == "probe_timeout"))
			if gctx.Err() == nil && checkKnownRange && len(ranges[name]) > 0 {
				if err := r.verifyFailedRanges(gctx, res, c.item.Files[name], ranges[name]); err != nil {
					res.healthy = false
					res.reason = probeErrorReason(err, "failed_range_check_incomplete")
					if isDefinitiveRangeFailure(err) {
						res.broken = true
						res.reason = "failed_range_unavailable"
						if isRepeatedLinkRejection(err) {
							res.reason = link.CodeRepeatedLinkRejection
						} else if res.protocol == config.ProtocolNZB {
							if reason := usenetContentFailureReason(err); reason != "" {
								res.reason = reason
							}
						}
					}
				}
			}
			if evidenceErr != nil {
				res.healthy = false
				res.incompleteReason = evidenceErr.Error()
			}
			after, afterErr := r.fileProbeFingerprint(c.item, name)
			switch {
			case gctx.Err() != nil:
				res.healthy, res.broken = false, false
				res.incompleteReason = checkInterruption(gctx)
			case err != nil || afterErr != nil:
				if res.healthy || res.broken {
					res.incompleteReason = "probe_target_unavailable"
				}
				res.healthy, res.broken = false, false
			case before != after:
				res.healthy, res.broken = false, false
				res.incompleteReason = "probe_target_changed"
			}
			res.sourceFingerprint = after
			if res.incompleteReason == "" && (res.healthy || res.broken) {
				// Save only proofs completed before cancellation. The lock covers
				// both maps through synchronous serialization of the snapshot.
				mu.Lock()
				if res.broken {
					p.Confirmed[name] = storage.HealthProbeFailure{Fingerprint: after, Reason: res.reason}
				} else {
					p.Verified[name] = after
				}
				snapshot := *h
				if err := r.manager.storage.SaveEntryHealth(&snapshot); err != nil {
					delete(p.Verified, name)
					delete(p.Confirmed, name)
					res.healthy, res.broken = false, false
					res.incompleteReason = "progress_persistence_failed"
				}
				mu.Unlock()
			}
			results[i] = res
			return nil
		})
	}
	_ = g.Wait()
	// A later file can change the source/account after an earlier file finished.
	// A deadline alone invalidates only the work that did not finish.
	for i := range results {
		res := &results[i]
		if !res.healthy && !res.broken {
			res.incompleteReason = cmp.Or(res.incompleteReason, res.reason, checkInterruption(ctx), "probe_incomplete")
			continue
		}
		current, err := r.fileProbeFingerprint(c.item, res.name)
		if err != nil || current != res.sourceFingerprint {
			res.healthy, res.broken = false, false
			res.incompleteReason = "probe_target_changed"
			delete(p.Verified, res.name)
			delete(p.Confirmed, res.name)
		}
	}
	return results
}

type boundedProbeWriter struct{ remaining int64 }

func isDefinitiveRangeFailure(err error) bool {
	var deferredArticle *customerror.DeferredArticleFailure
	if IsDeferredReadFailure(err) || errors.As(err, &deferredArticle) {
		return false
	}
	return allReadFailureCauses(err, func(cause error) bool {
		if cause == link.ErrRepeatedLinkRejection || explicitUnavailableLink(cause) ||
			cause == customerror.UsenetSegmentMissingError || cause == customerror.UsenetCorruptContentError ||
			cause == storage.ErrInvalidNZBMap {
			return true
		}
		switch e := cause.(type) {
		case *nntp.Error:
			return e != nil && e.Type == nntp.ErrorTypeArticleNotFound
		case *customerror.Error:
			// A provider's explicit missing-content response is different
			// from a signed CDN URL's first, refetchable 404/410.
			return e != nil && !e.IsRetryable() && (e.HTTPStatus() == http.StatusNotFound || e.HTTPStatus() == http.StatusGone)
		default:
			return false
		}
	})
}
func (w *boundedProbeWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, io.ErrShortWrite
	}
	w.remaining -= int64(len(p))
	return len(p), nil
}

func (r *Repair) verifyFailedRanges(ctx context.Context, res fileResult, file *storage.File, ranges []storage.FailedReadRange) error {
	if res.protocol == config.ProtocolNZB {
		return r.manager.usenet.VerifyFileRanges(ctx, res.infoHash, res.name, ranges)
	}
	e, err := r.manager.GetEntry(res.infoHash)
	if err != nil {
		return err
	}
	for _, failed := range ranges {
		if failed.Offset < 0 || failed.Length <= 0 || failed.Offset > file.Size || failed.Length > file.Size-failed.Offset {
			return errors.New("invalid failed range")
		}
		w := &boundedProbeWriter{remaining: failed.Length}
		if err := r.manager.Stream(link.WithoutRepair(ctx), e, res.name, failed.Offset, failed.Offset+failed.Length-1, w, nil, "health-recheck"); err != nil {
			return err
		}
		if w.remaining != 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return ctx.Err()
}
