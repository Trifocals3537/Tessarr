package torbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/pkg/debrid/common"
	"golang.org/x/sync/singleflight"
)

const (
	downloadListTTL    = 5 * time.Minute
	downloadRetryDelay = 5 * time.Second
)

type downloadCache struct {
	mu       sync.Mutex
	snapshot *downloadSnapshot
	expires  time.Time
	load     singleflight.Group
}

// A late response can update only the snapshot it checked. A failed page
// never publishes a partial account list.
type downloadSnapshot struct {
	mu     sync.Mutex
	items  map[string]availability
	checks singleflight.Group
}

type availability struct {
	hash       string
	retryAfter time.Time
}

// Only cancellation of the caller running a shared lookup allows a retry.
// A provider timeout can wrap a context error and must still back off.
var errLookupOwnerCanceled = errors.New("torbox availability lookup owner canceled")

func sharedAvailability(ctx context.Context, group *singleflight.Group, key string, lookup func() (any, error)) (any, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result := group.DoChan(key, lookup)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-result:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if r.Err != errLookupOwnerCanceled {
				return r.Val, r.Err
			}
			// Live waiters rejoin under the same key. One supplies its
			// own context and the rest share the replacement request.
		}
	}
}

// CheckFile checks provider placement, not the contents of a file. The
// account list is a fast path for positives only. A missing or unfinished
// download may simply have been added or completed since the list was read.
func (tb *Torbox) CheckFile(ctx context.Context, infohash, link string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := link
	path, qualified := strings.CutPrefix(link, "torbox://")
	if qualified {
		var file string
		id, file, _ = strings.Cut(path, "/")
		if n, err := strconv.Atoi(file); err != nil || n < 0 || strconv.Itoa(n) != file {
			return common.ErrPresenceUnverifiable
		}
	}
	if n, err := strconv.Atoi(id); err != nil || n <= 0 || strconv.Itoa(n) != id || strings.TrimSpace(infohash) == "" {
		return common.ErrPresenceUnverifiable
	}
	snap, err := tb.downloadList(ctx)
	if err != nil {
		return err
	}
	if known, err := snap.lookup(id, infohash); known {
		return err
	}

	key := id + ":" + strings.ToLower(infohash)
	_, err = sharedAvailability(ctx, &snap.checks, key, func() (any, error) {
		if known, err := snap.lookup(id, infohash); known {
			return nil, err
		}
		err := tb.checkDownload(ctx, id, infohash)
		// Share a confirmed absence with concurrent callers only. A later
		// check must be able to observe recovery. Back off on uncertain errors.
		if ctx.Err() != nil {
			return nil, errLookupOwnerCanceled
		}
		if !errors.Is(err, customerror.HosterUnavailableError) {
			item := availability{hash: infohash}
			if err != nil {
				item.retryAfter = time.Now().Add(downloadRetryDelay)
			}
			snap.mu.Lock()
			if _, ok := snap.items[id]; ok || len(snap.items) < torboxTorrentListMaxItems {
				snap.items[id] = item
			}
			snap.mu.Unlock()
		}
		return nil, err
	})
	if err != nil && !errors.Is(err, customerror.HosterUnavailableError) {
		return err
	}
	// A slow response can arrive after a newer list has already
	// observed recovery. Only its original snapshot can use it.
	if current, _ := tb.availability.current(); current != snap {
		return common.ErrPresenceUnverifiable
	}
	// Legacy links can be bare file IDs rather than torrent IDs. A
	// matching hash can confirm presence, but a miss proves nothing.
	if !qualified && err != nil {
		return common.ErrPresenceUnverifiable
	}
	return err
}

func (s *downloadSnapshot) lookup(id, hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.items[id]
	if !strings.EqualFold(entry.hash, hash) {
		return false, nil
	}
	if entry.retryAfter.IsZero() {
		return true, nil
	}
	if time.Now().Before(entry.retryAfter) {
		return true, common.ErrPresenceUnverifiable
	}
	return false, nil
}

func (c *downloadCache) current() (*downloadSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(c.expires) {
		return nil, nil
	}
	if c.snapshot == nil {
		return nil, common.ErrPresenceUnverifiable
	}
	return c.snapshot, nil
}

func (tb *Torbox) downloadList(ctx context.Context) (*downloadSnapshot, error) {
	c := &tb.availability
	if s, err := c.current(); s != nil || err != nil {
		return s, err
	}
	result, err := sharedAvailability(ctx, &c.load, "list", func() (any, error) {
		if s, err := c.current(); s != nil || err != nil {
			return s, err
		}
		s, err := tb.loadDownloadPresentBoundedContext(ctx, torboxTorrentListMaxPages, torboxTorrentListMaxItems)
		if ctx.Err() != nil {
			return nil, errLookupOwnerCanceled
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.snapshot = s
		if err != nil {
			c.expires = time.Now().Add(downloadRetryDelay)
			return nil, err
		}
		c.expires = time.Now().Add(downloadListTTL)
		return s, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*downloadSnapshot), nil
}

func (tb *Torbox) loadDownloadPresentBoundedContext(ctx context.Context, maxPages, maxItems int) (*downloadSnapshot, error) {
	if maxPages <= 0 || maxItems <= 0 {
		return nil, fmt.Errorf("torbox download-present list bounds must be positive")
	}

	offset := 0
	present := make(map[string]availability)
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var res TorrentsListResponse
		resp, err := tb.doGetContext(ctx, "/api/torrents/mylist", map[string]string{"offset": strconv.Itoa(offset), "files": "false", "bypass_cache": "true"}, &res)
		if err != nil {
			return nil, fmt.Errorf(
				"torbox download-present page %d at offset %d: %w",
				page+1,
				offset,
				err,
			)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("torbox API error: Status: %d", resp.StatusCode)
		}
		if !res.Success || res.Error != nil || res.Data == nil {
			return nil, fmt.Errorf("torbox API returned an unsuccessful download-present list response")
		}
		if len(*res.Data) == 0 {
			tb.logger.Info().Int("count", len(present)).Msg("loaded download_present cache for repair")
			return &downloadSnapshot{items: present}, nil
		}
		if len(*res.Data) > maxItems-len(present) {
			return nil, fmt.Errorf(
				"torbox download-present list exceeds %d items",
				maxItems,
			)
		}
		for _, torrent := range *res.Data {
			id := strconv.Itoa(torrent.Id)
			if _, exists := present[id]; exists {
				return nil, fmt.Errorf(
					"torbox download-present list repeated torrent ID %q at offset %d",
					id,
					offset,
				)
			}
			if torrent.Id <= 0 {
				return nil, common.ErrPresenceUnverifiable
			}
			if torrent.DownloadPresent && torrent.DownloadFinished {
				present[id] = availability{hash: torrent.Hash}
			} else {
				present[id] = availability{}
			}
		}
		nextOffset := offset + len(*res.Data)
		if nextOffset <= offset {
			return nil, fmt.Errorf(
				"torbox download-present list made no offset progress from %d",
				offset,
			)
		}
		offset = nextOffset
	}
	return nil, fmt.Errorf(
		"torbox download-present list exceeds %d non-empty pages",
		maxPages,
	)
}

// GET /torrents/myitem answers an absent ID with 404, success=true and
// explicit null data. A proxy's 404, missing fields, a different torrent
// or an unfinished transfer cannot authorize repair.
func (tb *Torbox) checkDownload(ctx context.Context, id, hash string) error {
	var res struct {
		Success bool
		Error   any
		Data    json.RawMessage
	}
	resp, err := tb.doGetContext(ctx, "/api/torrents/myitem", map[string]string{"id": id, "files": "false", "bypass_cache": "true"}, &res)
	if err != nil {
		return err
	}
	if !res.Success || res.Error != nil {
		return common.ErrPresenceUnverifiable
	}
	if resp.StatusCode == http.StatusNotFound && string(res.Data) == "null" {
		return customerror.HosterUnavailableError
	}

	var item struct {
		ID       int
		Hash     string
		Present  *bool `json:"download_present"`
		Finished bool  `json:"download_finished"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(res.Data, &item) != nil || strconv.Itoa(item.ID) != id ||
		!strings.EqualFold(item.Hash, hash) || item.Present == nil || !item.Finished {
		return common.ErrPresenceUnverifiable
	}
	if !*item.Present {
		return customerror.HosterUnavailableError
	}
	return nil
}
