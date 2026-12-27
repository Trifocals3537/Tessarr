package usenet

import (
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/Trifocals3537/tessarr/pkg/storage"
	"github.com/Trifocals3537/tessarr/pkg/usenet/fs/reader"
)

const (
	idleReaderTTL   = 2 * time.Minute
	maxIdleReaders  = 64
	maxIdleMetadata = 128 << 20
)

// A stream made of adjacent small ranges is playback too. Keep a few recent
// endpoints so interleaved probes or seeks cannot hide a continuation. This
// decision affects only the current request, never another viewer's hints.
func (e *fsEntry) inspection(start, end int64) bool {
	e.rangeMu.Lock()
	defer e.rangeMu.Unlock()
	probe := end-start <= reader.ProbeSize && (start == 0 || !slices.Contains(e.nextOffsets[:], start))
	copy(e.nextOffsets[1:], e.nextOffsets[:])
	e.nextOffsets[0] = end
	return probe
}

// The v2 decoder shares segment, article ID and optional source arrays across
// all files in a package. Detach just the selected file before retaining it.
// A shallow slice copy would still pin the ID and geometry arrays.
func compactSegments(src []storage.NZBSegment) []storage.NZBSegment {
	var idBytes, sources int
	for i := range src {
		idBytes += len(src[i].MessageID)
		if src[i].Source != nil {
			sources++
		}
	}
	var ids strings.Builder
	ids.Grow(idBytes)
	geometry := make([]storage.NZBArticleGeometry, sources)
	dst := slices.Clone(src)
	for i := range dst {
		s := &dst[i]
		start := ids.Len()
		ids.WriteString(s.MessageID)
		s.MessageID = ids.String()[start:]
		if s.Source != nil {
			geometry[0] = *s.Source
			s.Source = &geometry[0]
			geometry = geometry[1:]
		}
	}
	return dst
}

// Charge the decoded map and the streaming reader's parallel arrays, even
// before the latter are created. Payload blocks have a separate shared budget.
// The count bound also covers small readers' fixed costs, workers and handles.
func readerMetadataBytes(file *storage.NZBFile) int64 {
	const perSegment = int64(unsafe.Sizeof(storage.NZBSegment{})+unsafe.Sizeof(reader.SegmentMeta{})) +
		8 + 8 + 4 + 4 + 8 + 8 // offset, length, state, pin count, error pointer, access time
	n := int64(len(file.Segments)) * perSegment
	for i := range file.Segments {
		seg := &file.Segments[i]
		n += int64(len(seg.MessageID) + len(seg.Group))
		if seg.Source != nil {
			n += int64(unsafe.Sizeof(*seg.Source))
		}
	}
	return n
}

// fsMu serializes publishing, pinning and removal. Decoding, streaming and
// closing (which can wait for network and disk I/O) all run outside the lock.
func (u *Usenet) pinReader(key string, fresh *fsEntry) *fsEntry {
	u.initLifecycle()
	u.fsMu.Lock()
	defer u.fsMu.Unlock()
	if u.ctx.Err() != nil {
		return nil
	}
	entry, ok := u.fs.Load(key)
	if !ok {
		if fresh != nil {
			fresh.key = key
			fresh.refCount.Store(1)
			u.fs.Store(key, fresh)
		}
		return fresh
	}
	if entry.refCount.Add(1) == 1 {
		u.removeIdleLocked(entry)
	}
	return entry
}

func (u *Usenet) removeIdleLocked(entry *fsEntry) {
	if i := slices.Index(u.idleReaders, entry); i >= 0 {
		u.idleReaders = slices.Delete(u.idleReaders, i, i+1)
		u.idleMetadata -= entry.metadataBytes
	}
}

func (u *Usenet) detachLocked(entry *fsEntry) {
	u.removeIdleLocked(entry)
	u.fs.Delete(entry.key)
}

// Only the last consumer returns a reader to the idle list. Enforce the
// limits on release so bursts of inspections stay within budget between sweeps.
func (u *Usenet) releaseFS(key string) {
	u.fsMu.Lock()
	entry, ok := u.fs.Load(key)
	if !ok || entry.refCount.Add(-1) != 0 {
		u.fsMu.Unlock()
		return
	}
	if entry.metadataBytes > maxIdleMetadata {
		u.fs.Delete(key)
		u.fsMu.Unlock()
		entry.cleanup()
		return
	}
	entry.idleSince = time.Now()
	u.idleReaders = append(u.idleReaders, entry)
	u.idleMetadata += entry.metadataBytes
	var retired []*fsEntry
	for len(u.idleReaders) > maxIdleReaders || u.idleMetadata > maxIdleMetadata {
		// Prefer the oldest probe over a paused or recently seeking viewer.
		victim := u.idleReaders[0]
		for _, candidate := range u.idleReaders {
			if !candidate.playback.Load() {
				victim = candidate
				break
			}
		}
		u.detachLocked(victim)
		retired = append(retired, victim)
	}
	u.fsMu.Unlock()
	for _, victim := range retired {
		victim.cleanup()
	}
}

func (u *Usenet) expireIdleReaders(now time.Time) {
	for {
		u.fsMu.Lock()
		if len(u.idleReaders) == 0 || now.Sub(u.idleReaders[0].idleSince) < idleReaderTTL {
			u.fsMu.Unlock()
			return
		}
		entry := u.idleReaders[0]
		u.detachLocked(entry)
		u.fsMu.Unlock()
		entry.cleanup()
	}
}

func (u *Usenet) invalidateIdleReader(key string) {
	u.fsMu.Lock()
	entry, ok := u.fs.Load(key)
	if !ok || entry.refCount.Load() != 0 {
		u.fsMu.Unlock()
		return
	}
	u.detachLocked(entry)
	u.fsMu.Unlock()
	entry.cleanup()
}
