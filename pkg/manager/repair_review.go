package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Trifocals3537/tessarr/pkg/storage"
)

var ErrReplacementChanged = errors.New("the checked files or Arr links changed. Refresh and review the replacements again")

// ReplacementRevision binds a review to the stored evidence, including the
// owner, check time, fingerprint and every Arr file ID. Compute it here so
// JSON round trips through JavaScript cannot truncate file sizes or offsets.
func ReplacementRevision(h *storage.EntryHealth) string {
	if h == nil || h.Dirty || h.Cleared || h.Archived || h.CanonicalEntry != "" ||
		h.Status != storage.HealthBroken || h.ActiveRunID != "" {
		return ""
	}
	for _, file := range h.BrokenFiles {
		if file.ArrName != "" && file.ArrFileID > 0 {
			data, err := json.Marshal(h)
			if err != nil {
				return ""
			}
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:])
		}
	}
	return ""
}

// FixReviewed only admits explicit selections. An empty legacy request means
// "all", so a missing or malformed review must never fall back to FixBroken.
func (r *Repair) FixReviewed(ctx context.Context, reviews map[string]string) (*storage.RepairRun, error) {
	if len(reviews) == 0 {
		return nil, errors.New("review at least one replacement")
	}
	names := make([]string, 0, len(reviews))
	for name, revision := range reviews {
		if name == "" || name != strings.TrimSpace(name) || revision == "" {
			return nil, errors.New("each replacement needs an exact entry name and a review revision")
		}
		names = append(names, name)
	}
	return r.fixBroken(ctx, names, reviews)
}
