package usenet

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/Trifocals3537/tessarr/pkg/storage"
)

func TestCompactSegmentsDetachesPackageArrays(t *testing.T) {
	src := []storage.NZBSegment{
		{MessageID: "first@fixture", Number: 1, Bytes: 10, EndOffset: 9},
		{MessageID: "second@fixture", Number: 2, Bytes: 10, StartOffset: 10, EndOffset: 19,
			Source: &storage.NZBArticleGeometry{Size: 20, Bytes: 10, Offset: 10, Part: 2, Total: 2}},
	}
	got := compactSegments(src)
	if !reflect.DeepEqual(src, got) || &src[0] == &got[0] || got[1].Source == src[1].Source {
		t.Fatal("compacted map must preserve values and own its segment and geometry arrays")
	}
	for i := range src {
		if unsafe.StringData(src[i].MessageID) == unsafe.StringData(got[i].MessageID) {
			t.Fatal("reader still retains package-wide message IDs")
		}
	}
}

func TestReaderCacheBudgetAndPlaybackPriority(t *testing.T) {
	u := newMetadataTestUsenet(t)
	var closed atomic.Int32
	add := func(key string, size int64, playback bool) *fsEntry {
		e := &fsEntry{metadataBytes: size, readerCleanup: func() { closed.Add(1) }}
		e.playback.Store(playback)
		return u.pinReader(key, e)
	}
	active := add("active", maxIdleMetadata+1, true)
	if u.pinReader("active", nil) != active {
		t.Fatal("concurrent viewer did not share the same reader")
	}
	u.releaseFS("active")
	paused := add("paused", maxIdleMetadata/2, true)
	u.releaseFS("paused")
	for i := range 4 * maxIdleReaders {
		key := fmt.Sprint(i)
		add(key, 1024, false)
		u.releaseFS(key)
	}
	if len(u.idleReaders) != maxIdleReaders || u.fs.Size() != maxIdleReaders+1 {
		t.Fatalf("reader burst retained %d idle / %d total", len(u.idleReaders), u.fs.Size())
	}
	add("large", maxIdleMetadata/2, false)
	u.releaseFS("large")
	if len(u.idleReaders) != 2 || u.idleMetadata != maxIdleMetadata || u.idleReaders[0] != paused {
		t.Fatal("byte pressure should evict idle probes first")
	}
	if u.pinReader("paused", nil) != paused || u.idleMetadata != maxIdleMetadata/2 {
		t.Fatal("a resumed reader was evicted or charged while active")
	}
	u.expireIdleReaders(time.Now().Add(idleReaderTTL))
	u.invalidateIdleReader("active")
	if u.fs.Size() != 2 || u.idleMetadata != 0 || active.refCount.Load() != 1 {
		t.Fatal("expiry or invalidation disturbed active playback")
	}
	u.releaseFS("active")
	if _, ok := u.fs.Load("active"); ok {
		t.Fatal("oversized reader retained after final release")
	}
	u.releaseFS("paused")
	u.invalidateIdleReader("paused")
	if u.idleMetadata != 0 || u.fs.Size() != 0 || closed.Load() != 4*maxIdleReaders+3 {
		t.Fatalf("unbalanced teardown: %d closed, %d bytes retained", closed.Load(), u.idleMetadata)
	}
}

func TestReaderCachePinDuringEviction(t *testing.T) {
	u := newMetadataTestUsenet(t)
	started, resume := make(chan struct{}), make(chan struct{})
	first := &fsEntry{readerCleanup: func() { close(started); <-resume }}
	u.pinReader("same", first)
	u.releaseFS("same")
	done := make(chan struct{})
	go func() {
		defer close(done)
		u.expireIdleReaders(time.Now().Add(idleReaderTTL))
	}()
	<-started
	second := u.pinReader("same", &fsEntry{})
	close(resume)
	<-done
	if second == first {
		t.Fatal("reacquired a reader during teardown")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if u.pinReader("same", nil) != second {
					t.Error("lost pinned reader")
					return
				}
				u.releaseFS("same")
				u.invalidateIdleReader("same")
			}
		})
	}
	wg.Wait()
	u.releaseFS("same")
	if len(u.idleReaders) != 1 || u.idleReaders[0] != second {
		t.Fatal("lost or double-counted the replacement reader")
	}
}

func TestReaderCacheCloseFencesLateOpens(t *testing.T) {
	u := newMetadataTestUsenet(t)
	e := u.pinReader("current", &fsEntry{})
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.getOrCreateReader(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("opened a reader during shutdown: %v", err)
	}
	if u.pinReader("late", &fsEntry{}) != nil || u.fs.Size() != 0 {
		t.Fatal("published a reader after the cache closed")
	}
}
