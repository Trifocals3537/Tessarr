package vfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/internal/nntp"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/manager/link"
	"github.com/Trifocals3537/tessarr/pkg/mount/dfs/vfs/ranges"
	"github.com/Trifocals3537/tessarr/pkg/storage"
	"github.com/Trifocals3537/tessarr/pkg/usenet/fs/reader"
)

const (
	testKiB = int64(1024)
	testMiB = 1024 * testKiB
)

func TestCurrentKickerInterval(t *testing.T) {
	dls := &Downloaders{}

	if got := dls.currentKickerInterval(); got != kickerInterval {
		t.Fatalf("unexpected interval without waiters: got %s, want %s", got, kickerInterval)
	}

	dls.waiterCount.Store(1)
	if got := dls.currentKickerInterval(); got != activeWaiterKickerInterval {
		t.Fatalf("unexpected interval with waiters: got %s, want %s", got, activeWaiterKickerInterval)
	}
}

func getMaxOffset(dl *downloader) int64 {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	return dl.maxOffset
}

func schedulerTestDownloader(dls *Downloaders, start, targetEnd int64, priority bool) *downloader {
	ctx, cancel := context.WithCancel(dls.ctx)
	return &downloader{
		dls:              dls,
		quit:             make(chan struct{}),
		kick:             make(chan struct{}, 1),
		ctx:              ctx,
		cancel:           cancel,
		start:            start,
		offset:           start,
		maxOffset:        targetEnd,
		baseChunkSize:    4 * testMiB,
		currentChunkSize: 4 * testMiB,
		priority:         priority,
	}
}

func downloaderStopped(dl *downloader) bool {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	return dl.stopped
}

func TestEnsureDownloaderLockedCapsActiveWorkersForLiveReaders(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cache := &Cache{}
	item := &CacheItem{cache: cache, info: ItemInfo{Size: 512 * testMiB}}
	dls := &Downloaders{ctx: ctx, cancel: cancel, item: item, chunkSize: 4 * testMiB, readAheadSize: 16 * testMiB}
	first := schedulerTestDownloader(dls, 0, 16*testMiB, false)
	second := schedulerTestDownloader(dls, 128*testMiB, 144*testMiB, false)
	dls.dls = []*downloader{first, second}
	dls.waiters = []waiter{
		{r: ranges.Range{Pos: 0, Size: 128 * testKiB}},
		{r: ranges.Range{Pos: 128 * testMiB, Size: 128 * testKiB}},
		{r: ranges.Range{Pos: 256 * testMiB, Size: 128 * testKiB}, priority: true},
	}

	if err := dls.ensureDownloaderLocked(dls.waiters[2].r, true); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}
	if got := dls.activeDownloaderCountLocked(); got != maxFileDownloaders {
		t.Fatalf("active downloaders = %d, want %d", got, maxFileDownloaders)
	}
	if downloaderStopped(first) || downloaderStopped(second) {
		t.Fatal("scheduler preempted a worker still serving a live reader")
	}
	if got := cache.schedulerPreemptions.Load(); got != 0 {
		t.Fatalf("scheduler preemptions = %d, want 0", got)
	}
}

func TestEnsureDownloaderLockedPreemptsOnlyObsoleteReadAhead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cache := &Cache{}
	item := &CacheItem{cache: cache, info: ItemInfo{Size: 512 * testMiB}}
	dls := &Downloaders{ctx: ctx, cancel: cancel, item: item, chunkSize: 4 * testMiB, readAheadSize: 16 * testMiB}
	bulk := schedulerTestDownloader(dls, 0, 16*testMiB, false)
	probe := schedulerTestDownloader(dls, 128*testMiB, 129*testMiB, true)
	dls.dls = []*downloader{bulk, probe}
	request := ranges.Range{Pos: 256 * testMiB, Size: 128 * testKiB}
	if err := dls.appendWaiterLocked(waiter{r: request, errChan: make(chan error, 1)}); err != nil {
		t.Fatalf("append waiter: %v", err)
	}

	if err := dls.ensureDownloaderLocked(request, false); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}
	if !downloaderStopped(bulk) {
		t.Fatal("obsolete bulk read-ahead was not preempted")
	}
	if downloaderStopped(probe) {
		t.Fatal("bulk request preempted a priority probe")
	}
	if got := dls.activeDownloaderCountLocked(); got != 1 {
		t.Fatalf("active downloaders after preemption = %d, want 1", got)
	}
	if got := cache.schedulerPreemptions.Load(); got != 1 {
		t.Fatalf("scheduler preemptions = %d, want 1", got)
	}
	cancel()
}

func TestEnsureDownloaderLockedStartsReplacementOnlyAfterSlotIsFree(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cache := &Cache{}
	item := &CacheItem{cache: cache, info: ItemInfo{Size: 512 * testMiB}}
	dls := &Downloaders{
		parentCtx:     context.Background(),
		ctx:           ctx,
		cancel:        cancel,
		item:          item,
		chunkSize:     4 * testMiB,
		readAheadSize: 16 * testMiB,
	}
	bulk := schedulerTestDownloader(dls, 0, 16*testMiB, false)
	probe := schedulerTestDownloader(dls, 128*testMiB, 129*testMiB, true)
	dls.dls = []*downloader{bulk, probe}
	request := ranges.Range{Pos: 256 * testMiB, Size: 128 * testKiB}
	if err := dls.appendWaiterLocked(waiter{r: request, errChan: make(chan error, 1)}); err != nil {
		t.Fatalf("append waiter: %v", err)
	}

	if err := dls.ensureDownloaderLocked(request, false); err != nil {
		t.Fatalf("first ensureDownloaderLocked returned error: %v", err)
	}
	if got := cache.activeDownloads.Load(); got != 0 {
		t.Fatalf("replacement started before canceled worker exited: active=%d", got)
	}

	started := make(chan struct{}, 1)
	dls.runDownloader = func(dl *downloader) (int64, error) {
		started <- struct{}{}
		<-dl.ctx.Done()
		return 0, dl.ctx.Err()
	}
	if err := dls.ensureDownloaderLocked(request, false); err != nil {
		t.Fatalf("second ensureDownloaderLocked returned error: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("replacement downloader did not start after a slot became available")
	}
	if got := dls.activeDownloaderCountLocked(); got != maxFileDownloaders {
		t.Fatalf("active downloaders = %d, want %d", got, maxFileDownloaders)
	}
	if got := cache.activeDownloads.Load(); got != 1 {
		t.Fatalf("running replacement gauge = %d, want 1", got)
	}

	dls.StopAll()
}

func TestEnsureDownloaderLockedIgnoresStoppedWorkerNearRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cache := &Cache{}
	item := &CacheItem{cache: cache, info: ItemInfo{Size: 64 * testMiB}}
	dls := &Downloaders{
		parentCtx:     context.Background(),
		ctx:           ctx,
		cancel:        cancel,
		item:          item,
		chunkSize:     4 * testMiB,
		readAheadSize: 16 * testMiB,
	}
	request := ranges.Range{Pos: 8 * testMiB, Size: 128 * testKiB}
	stopped := schedulerTestDownloader(dls, request.Pos, request.End()+16*testMiB, false)
	stopped.stop()
	dls.dls = []*downloader{stopped}
	if err := dls.appendWaiterLocked(waiter{r: request, errChan: make(chan error, 1)}); err != nil {
		t.Fatalf("append waiter: %v", err)
	}

	started := make(chan struct{}, 1)
	dls.runDownloader = func(dl *downloader) (int64, error) {
		started <- struct{}{}
		<-dl.ctx.Done()
		return 0, dl.ctx.Err()
	}
	if err := dls.ensureDownloaderLocked(request, false); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stopped nearby downloader prevented replacement from starting")
	}
	if got := dls.activeDownloaderCountLocked(); got != 1 {
		t.Fatalf("active downloaders = %d, want 1", got)
	}
	dls.StopAll()
}

func TestAppendWaiterLockedBoundsPerFileQueue(t *testing.T) {
	cache := &Cache{}
	dls := &Downloaders{item: &CacheItem{cache: cache}}
	for index := 0; index < maxFileWaiters; index++ {
		if err := dls.appendWaiterLocked(waiter{
			r:       ranges.Range{Pos: int64(index), Size: 1},
			errChan: make(chan error, 1),
		}); err != nil {
			t.Fatalf("append waiter %d: %v", index, err)
		}
	}
	err := dls.appendWaiterLocked(waiter{r: ranges.Range{Size: 1}, errChan: make(chan error, 1)})
	if err == nil {
		t.Fatal("queue accepted a waiter beyond its bound")
	}
	if !customerror.IsRetriableError(err) {
		t.Fatalf("queue-full error is not retryable: %v", err)
	}
	if got := cache.pendingReads.Load(); got != maxFileWaiters {
		t.Fatalf("pending read gauge = %d, want %d", got, maxFileWaiters)
	}
	if got := cache.schedulerQueueFull.Load(); got != 1 {
		t.Fatalf("queue-full count = %d, want 1", got)
	}
	for _, w := range dls.waiters {
		dls.finishWaiterLocked(w)
	}
	dls.waiters = nil
	if got := cache.pendingReads.Load(); got != 0 {
		t.Fatalf("pending read gauge after drain = %d, want 0", got)
	}
}

func TestFinishWaiterRecordsBoundedSchedulerLatency(t *testing.T) {
	cache := &Cache{}
	dls := &Downloaders{item: &CacheItem{cache: cache}}
	w := waiter{enqueuedAt: time.Now().Add(-10 * time.Millisecond)}
	dls.waiterCount.Store(1)
	cache.pendingReads.Store(1)
	dls.finishWaiterLocked(w)

	if got := cache.readWaitCount.Load(); got != 1 {
		t.Fatalf("read wait count = %d, want 1", got)
	}
	if got := cache.readWaitMaxNanos.Load(); got < int64(10*time.Millisecond) {
		t.Fatalf("max read wait = %s, want at least 10ms", time.Duration(got))
	}
	if got := dls.waiterCount.Load(); got != 0 {
		t.Fatalf("waiter count = %d, want 0", got)
	}
	if got := cache.pendingReads.Load(); got != 0 {
		t.Fatalf("pending reads = %d, want 0", got)
	}
}

func TestEnsureDownloaderLocked_ExtendsMissByReadAhead(t *testing.T) {
	const (
		reqPos    = 10 * testMiB
		reqSize   = 128 * testKiB
		readAhead = 16 * testMiB
	)

	item := &CacheItem{
		info: ItemInfo{
			Size: 64 * testMiB,
		},
	}

	dl := &downloader{
		start:     reqPos,
		offset:    reqPos,
		maxOffset: reqPos + reqSize,
	}

	dls := &Downloaders{
		item:          item,
		chunkSize:     4 * testMiB,
		readAheadSize: readAhead,
		dls:           []*downloader{dl},
	}

	req := ranges.Range{Pos: reqPos, Size: reqSize}
	if err := dls.ensureDownloaderLocked(req, false); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}

	want := req.End() + readAhead
	got := getMaxOffset(dl)
	if got != want {
		t.Fatalf("unexpected maxOffset: got %d, want %d", got, want)
	}
}

func TestEnsureDownloaderLocked_CachedRequestPrefetchesGap(t *testing.T) {
	const (
		reqPos    = 0
		reqSize   = 128 * testKiB
		readAhead = 16 * testMiB
	)

	item := &CacheItem{
		info: ItemInfo{
			Size: 64 * testMiB,
			Rs: ranges.Ranges{
				{Pos: 0, Size: 1 * testMiB}, // request is cached, look-ahead has a gap after 1 MiB
			},
		},
	}

	dl := &downloader{
		start:     512 * testKiB,
		offset:    2 * testMiB,
		maxOffset: 2 * testMiB,
	}

	dls := &Downloaders{
		item:          item,
		chunkSize:     4 * testMiB,
		readAheadSize: readAhead,
		dls:           []*downloader{dl},
	}

	req := ranges.Range{Pos: reqPos, Size: reqSize}
	if err := dls.ensureDownloaderLocked(req, false); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}

	want := req.End() + readAhead
	got := getMaxOffset(dl)
	if got != want {
		t.Fatalf("unexpected maxOffset: got %d, want %d", got, want)
	}
}

func TestEnsureDownloaderLocked_CachedWindowFullDoesNotExtend(t *testing.T) {
	const (
		reqPos    = 0
		reqSize   = 128 * testKiB
		readAhead = 16 * testMiB
	)

	item := &CacheItem{
		info: ItemInfo{
			Size: 64 * testMiB,
			Rs: ranges.Ranges{
				{Pos: 0, Size: 32 * testMiB}, // request + look-ahead fully cached
			},
		},
	}

	dl := &downloader{
		start:     0,
		offset:    2 * testMiB,
		maxOffset: 2 * testMiB,
	}

	dls := &Downloaders{
		item:          item,
		chunkSize:     4 * testMiB,
		readAheadSize: readAhead,
		dls:           []*downloader{dl},
	}

	req := ranges.Range{Pos: reqPos, Size: reqSize}
	if err := dls.ensureDownloaderLocked(req, false); err != nil {
		t.Fatalf("ensureDownloaderLocked returned error: %v", err)
	}

	want := int64(2 * testMiB)
	got := getMaxOffset(dl)
	if got != want {
		t.Fatalf("unexpected maxOffset when window is full: got %d, want %d", got, want)
	}
}

func TestStopAllClearsWaiters(t *testing.T) {
	parentCtx := context.Background()
	ctx, cancel := context.WithCancel(parentCtx)

	dls := &Downloaders{
		parentCtx: parentCtx,
		ctx:       ctx,
		cancel:    cancel,
	}

	errCh := make(chan error, 1)
	dls.waiters = append(dls.waiters, waiter{
		r:       ranges.Range{Pos: 0, Size: 1},
		errChan: errCh,
	})
	dls.waiterCount.Store(1)

	dls.StopAll()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected waiter to receive stop error")
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("waiter was not unblocked by StopAll")
	}

	if got := dls.waiterCount.Load(); got != 0 {
		t.Fatalf("unexpected waiter count after StopAll: got %d, want 0", got)
	}
}

func TestCacheItemReleaseStopsDownloadersOnZeroOpens(t *testing.T) {
	parentCtx := context.Background()
	ctx, cancel := context.WithCancel(parentCtx)

	dls := &Downloaders{
		parentCtx: parentCtx,
		ctx:       ctx,
		cancel:    cancel,
	}

	item := &CacheItem{
		downloaders: dls,
	}
	item.opens.Store(1)

	item.Release()

	select {
	case <-ctx.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected downloader context to be canceled when opens reaches zero")
	}

	if got := item.opens.Load(); got != 0 {
		t.Fatalf("unexpected opens after release: got %d, want 0", got)
	}
}

type dfsTestStream struct {
	reader *bytes.Reader
	size   int64
	closed bool
}

func newDFSTestStream(data []byte, offset int64) *dfsTestStream {
	reader := bytes.NewReader(data)
	_, _ = reader.Seek(offset, io.SeekStart)
	return &dfsTestStream{reader: reader, size: int64(len(data))}
}

func (s *dfsTestStream) Read(p []byte) (int, error)         { return s.reader.Read(p) }
func (s *dfsTestStream) Seek(o int64, w int) (int64, error) { return s.reader.Seek(o, w) }
func (s *dfsTestStream) Size() int64                        { return s.size }
func (s *dfsTestStream) Prime() error                       { return nil }
func (s *dfsTestStream) Close() error {
	s.closed = true
	return nil
}

func newReadFailureItem(t *testing.T, size, limit int64) *CacheItem {
	t.Helper()
	c := newQuotaTestCache(t, t.TempDir(), limit)
	item := newQuotaTestItem(t, c, "entry/video.mkv", size)
	item.downloaders = NewDownloaders(t.Context(), nil, item, c.config)
	t.Cleanup(func() { _ = item.Close() })
	return item
}

func TestDFSCooldownPreservesCachedBytesAndDefersOnlyMisses(t *testing.T) {
	const data = "goodmore"
	item := newReadFailureItem(t, int64(len(data)), 0)
	if _, _, err := item.WriteAtNoOverwrite([]byte(data[:4]), 0); err != nil {
		t.Fatal(err)
	}
	dls := item.downloaders
	missing := &nntp.Error{Type: nntp.ErrorTypeArticleNotFound, ArticleReason: nntp.ArticleAbsent}
	var opens atomic.Int32
	dls.openStream = func(_ context.Context, offset, end int64) (manager.StreamReader, error) {
		if opens.Add(1) == 1 {
			return nil, missing
		}
		return newDFSTestStream([]byte(data), offset), nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	buf := make([]byte, 4)
	if n, err := item.ReadAtContext(ctx, buf[:1], 4); n != 0 || !errors.Is(err, missing) || !dls.circuitOpen.Load() {
		t.Fatalf("original failure lost: n=%d err=%v", n, err)
	}
	if n, err := item.ReadAtContext(ctx, buf, 0); err != nil || n != 4 || string(buf) != data[:4] {
		t.Errorf("cached read during cooldown: n=%d data=%q err=%v", n, buf, err)
	}
	if err := dls.DownloadWithPriority(ctx, ranges.Range{Pos: 0, Size: 4}, false); err != nil {
		t.Errorf("speculative read-ahead blocked a cache hit: %v", err)
	}
	n, err := item.ReadAtContext(ctx, buf[:2], 6)
	if d := manager.DiagnoseStreamFailure(err); n != 0 || errors.Is(err, missing) || d.Class != "local_cooldown" || !d.Retryable || d.ArticleReason != "" {
		t.Errorf("unattempted range inherited provider evidence: n=%d err=%v diagnostic=%+v", n, err, d)
	}
	if opens.Load() != 1 || item.cache.circuitBreakers.Load() != 1 {
		t.Fatalf("cooldown opened another source or lost its breaker: opens=%d", opens.Load())
	}
	dls.mu.Lock()
	dls.circuitUntil = time.Now().Add(-time.Second)
	dls.mu.Unlock()
	if n, err := item.ReadAtContext(ctx, buf, 4); n != 4 || err != nil || string(buf) != data[4:] ||
		opens.Load() != 2 || item.cache.circuitBreakers.Load() != 0 {
		t.Fatalf("read after expiry: n=%d data=%q err=%v opens=%d", n, buf, err, opens.Load())
	}
}

// Read both segments at once. The first is available, but the reader cannot
// return any bytes until it has fetched the entire requested range.
func missingSecondSegment(t *testing.T) error {
	t.Helper()
	pools := reader.NewPools(0)
	defer pools.Close()
	segments := []reader.SegmentMeta{
		{Number: 1, Bytes: 4, StartOffset: 0, EndOffset: 3},
		{Number: 2, Bytes: 4, StartOffset: 4, EndOffset: 7},
	}
	sr, err := reader.NewStreamingReader(t.Context(), &nntp.Client{}, segments,
		reader.WithDiskPath(t.TempDir()), reader.WithPools(pools), reader.WithPrefetchAhead(0),
		reader.WithRecoveredArticle(func(_ context.Context, seg reader.SegmentMeta, dst io.Writer) (bool, error) {
			if seg.Number == 2 {
				return false, &nntp.Error{Type: nntp.ErrorTypeArticleNotFound, Code: 430}
			}
			_, err := io.WriteString(dst, "good")
			return true, err
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	n, err := sr.ReadAt(make([]byte, 8), 0)
	var failure *reader.SegmentReadFailure
	if n != 0 || !errors.As(err, &failure) || failure.Offset != 4 {
		t.Fatalf("expected a zero-byte read failing at offset 4, got n=%d err=%v", n, err)
	}
	return err
}

func TestDFSFailureOnlyReportsTheAttemptedRange(t *testing.T) {
	t.Run("write cursor", func(t *testing.T) {
		checkDFSFailureRange(t, &nntp.Error{Type: nntp.ErrorTypeArticleNotFound, Code: 430}, 0)
	})
	t.Run("wrapped later segment", func(t *testing.T) {
		checkDFSFailureRange(t, customerror.NewArticleNotFoundError(missingSecondSegment(t)), 1)
	})
}

func checkDFSFailureRange(t *testing.T, missing error, failedReader int) {
	t.Helper()
	item := newReadFailureItem(t, 8, 0)
	dls := item.downloaders
	dls.openStream = func(context.Context, int64, int64) (manager.StreamReader, error) {
		return nil, missing
	}
	// Queue both readers before the worker can complete the first request.
	first, second := make(chan error, 1), make(chan error, 1)
	start := func() error {
		dls.mu.Lock()
		defer dls.mu.Unlock()
		for i, ch := range []chan error{first, second} {
			if err := dls.appendWaiterLocked(waiter{r: ranges.Range{Pos: int64(i * 4), Size: 4}, errChan: ch}); err != nil {
				return err
			}
		}
		return dls.ensureDownloaderLocked(ranges.Range{Pos: 0, Size: 8}, true)
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for i, ch := range []chan error{first, second} {
		select {
		case err := <-ch:
			if i == failedReader && !errors.Is(err, missing) {
				t.Errorf("reader %d lost the article failure: %v", i, err)
			} else if i != failedReader && !manager.IsDeferredReadFailure(err) {
				t.Errorf("unaffected reader %d received a fresh failure: %v", i, err)
			}
		case <-ctx.Done():
			t.Fatalf("reader %d still blocked", i)
		}
	}
	dls.mu.Lock()
	defer dls.mu.Unlock()
	if dls.waiterCount.Load() != 0 || item.cache.pendingReads.Load() != 0 {
		t.Fatal("failed readers were left queued")
	}
}

func TestDFSRespectsTerminalSessionFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"article destination", customerror.NewDestinationWriteError(io.ErrShortWrite)},
		{"missing file", link.ErrorCodeToLinkError("file_not_available")},
		{"invalid map", storage.ErrInvalidNZBMap},
		{"provider cooldown", manager.NewStreamFileCircuitOpenError(time.Minute)},
		{"article cooldown from another range", customerror.NewDeferredArticleNotFoundError(missingSecondSegment(t))},
		{"exhausted timeout", &manager.StreamSessionExhaustedError{Err: context.DeadlineExceeded, Attempts: 3}},
		{"exhausted read", &manager.StreamSessionExhaustedError{Err: io.ErrUnexpectedEOF, Attempts: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := newReadFailureItem(t, 4, 0)
			var opens atomic.Int32
			item.downloaders.openStream = func(_ context.Context, offset, end int64) (manager.StreamReader, error) {
				if opens.Add(1) == 1 {
					return nil, tc.err
				}
				return newDFSTestStream([]byte("good"), offset), nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			buf := make([]byte, 4)
			if n, err := item.ReadAtContext(ctx, buf, 0); n != 0 || !errors.Is(err, tc.err) || opens.Load() != 1 {
				t.Fatalf("one read consumed multiple sessions: n=%d err=%v opens=%d", n, err, opens.Load())
			}
			if n, err := item.ReadAtContext(ctx, buf, 0); n != 4 || err != nil || string(buf) != "good" || opens.Load() != 2 {
				t.Fatalf("independent retry: n=%d data=%q err=%v opens=%d", n, buf, err, opens.Load())
			}
		})
	}
}

func TestDFSTransientOpenFailureStillRecovers(t *testing.T) {
	item := newReadFailureItem(t, 4, 0)
	var opens atomic.Int32
	item.downloaders.openStream = func(_ context.Context, offset, end int64) (manager.StreamReader, error) {
		if opens.Add(1) == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return newDFSTestStream([]byte("good"), offset), nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	buf := make([]byte, 4)
	if n, err := item.ReadAtContext(ctx, buf, 0); n != 4 || err != nil || string(buf) != "good" || opens.Load() != 2 {
		t.Fatalf("transient recovery: n=%d data=%q err=%v opens=%d", n, buf, err, opens.Load())
	}
}

func TestDFSQuotaDenialIsLocalAndAllowsNextRead(t *testing.T) {
	item := newReadFailureItem(t, 4, 4)
	if !item.cache.quota.tryReserve(1) {
		t.Fatal("could not reserve cache space")
	}
	var opens atomic.Int32
	item.downloaders.openStream = func(_ context.Context, offset, end int64) (manager.StreamReader, error) {
		opens.Add(1)
		return newDFSTestStream([]byte("good"), offset), nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	buf := make([]byte, 4)
	n, err := item.ReadAtContext(ctx, buf, 0)
	if d := manager.DiagnoseStreamFailure(err); n != 0 || !errors.Is(err, ErrCacheDiskLimit) || d.Class != "local_write" ||
		opens.Load() != 1 || item.downloaders.circuitOpen.Load() {
		t.Errorf("quota denial: n=%d err=%v diagnostic=%+v opens=%d", n, err, d, opens.Load())
	}
	item.cache.quota.cancel(1)
	if n, err := item.ReadAtContext(ctx, buf, 0); n != 4 || err != nil || string(buf) != "good" || opens.Load() != 2 {
		t.Fatalf("read after quota recovery: n=%d data=%q err=%v opens=%d", n, buf, err, opens.Load())
	}
}

func TestNZBHeaderInspectionThenSequentialPlayback(t *testing.T) {
	const head = 16 * testKiB
	data := bytes.Repeat([]byte("ABCDEFGH"), 1<<19)
	c := newQuotaTestCache(t, t.TempDir(), 0)
	item := newQuotaTestItem(t, c, "entry/video.mkv", int64(len(data)))
	item.entry = &storage.Entry{Protocol: config.ProtocolNZB}
	dls := &Downloaders{ctx: t.Context(), item: item, chunkSize: testMiB, readAheadSize: testMiB}
	dl := schedulerTestDownloader(dls, 0, 0, false)
	dls.dls = []*downloader{dl}
	defer dl.closeStream()
	var ends []int64
	dls.openStream = func(_ context.Context, offset, end int64) (manager.StreamReader, error) {
		ends = append(ends, end)
		if end == 0 {
			end = int64(len(data))
		}
		return newDFSTestStream(data[:end], offset), nil
	}
	if err := dls.ensureDownloaderLocked(ranges.Range{Size: head}, false); err != nil || getMaxOffset(dl) != head {
		t.Fatalf("probe extended to %d: %v", getMaxOffset(dl), err)
	}
	close(dl.quit) // Leave the loop as soon as the requested range is filled.
	if n, err := dl.run(); err != nil || n != head || dl.stream != nil || dl.currentChunkSize != 4*testMiB {
		t.Fatalf("probe expanded, resized the playback window or kept a session: %d bytes, %v", n, err)
	}
	if err := dls.ensureDownloaderLocked(ranges.Range{Pos: head, Size: head}, false); err != nil || getMaxOffset(dl) != 2*head+testMiB {
		t.Fatalf("playback did not restore DFS read-ahead: %d, %v", getMaxOffset(dl), err)
	}
	for _, r := range [][2]int64{{head, testMiB}, {testMiB, 2 * testMiB}} {
		if _, err := dl.streamChunk(r[0], r[1], false); err != nil {
			t.Fatal(err)
		}
	}
	if len(ends) != 2 || ends[0] != head || ends[1] != 0 {
		t.Fatalf("session bounds = %v, want one probe then one persistent playback stream", ends)
	}
	got := make([]byte, 2*testMiB)
	if n, err := item.buf.ReadAt(got, 0); err != nil || n != len(got) || !bytes.Equal(got, data[:len(got)]) {
		t.Fatalf("data changed at the probe boundary: %d, %v", n, err)
	}
}

func TestNZBOverlappingHeaderInspection(t *testing.T) {
	const head = 16 * testKiB
	item := newQuotaTestItem(t, newQuotaTestCache(t, t.TempDir(), 0), "entry/video.mkv", 128*testMiB)
	item.entry = &storage.Entry{Protocol: config.ProtocolNZB}
	dls := &Downloaders{ctx: t.Context(), item: item, chunkSize: 4 * testMiB, readAheadSize: testMiB}
	dl := schedulerTestDownloader(dls, 0, 0, false)
	dls.dls = []*downloader{dl}
	defer dl.closeStream()
	close(dl.quit) // Return from run after each requested range is filled.

	data := make([]byte, 2*head+dls.chunkSize)
	var start, limit int64
	var disabled bool
	dls.openStream = func(ctx context.Context, offset, end int64) (manager.StreamReader, error) {
		start, limit = offset, end
		disabled = reader.ReadAheadDisabled(ctx)
		return newDFSTestStream(data, offset), nil
	}
	for _, end := range []int64{head, 2 * head} {
		if err := dls.ensureDownloaderLocked(ranges.Range{Size: end}, isProbeRead(0, end, item.info.Size)); err != nil {
			t.Fatal(err)
		}
		n, err := dl.run()
		if start != end-head || limit != end || n != head || err != nil {
			t.Fatalf("header [0,%d) opened [%d,%d), wrote %d: %v", end, start, limit, n, err)
		}
	}
	if !disabled {
		t.Fatal("overlapping header allowed Usenet read-ahead")
	}
	// A genuine continuation on the same downloader must resume playback.
	if err := dls.ensureDownloaderLocked(ranges.Range{Pos: 2 * head, Size: head}, false); err != nil {
		t.Fatal(err)
	}
	if n, err := dl.run(); err != nil || start != 2*head || limit != 0 || disabled || n != dls.chunkSize {
		t.Fatalf("playback opened [%d,%d), disabled=%t, wrote %d: %v", start, limit, disabled, n, err)
	}
}

func TestDownloaderReusesPersistentStreamAcrossChunks(t *testing.T) {
	data := []byte("abcdefgh")
	cache := newQuotaTestCache(t, t.TempDir(), 0)
	item := newQuotaTestItem(t, cache, "entry/video.mkv", int64(len(data)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dls := &Downloaders{ctx: ctx, cancel: cancel, item: item}
	var opened []*dfsTestStream
	dls.openStream = func(_ context.Context, offset, _ int64) (manager.StreamReader, error) {
		stream := newDFSTestStream(data, offset)
		opened = append(opened, stream)
		return stream, nil
	}
	dl := schedulerTestDownloader(dls, 0, int64(len(data)), false)

	if written, err := dl.streamChunk(0, 4, false); err != nil || written != 4 {
		t.Fatalf("first chunk = %d, %v", written, err)
	}
	if written, err := dl.streamChunk(4, 8, false); err != nil || written != 4 {
		t.Fatalf("second chunk = %d, %v", written, err)
	}
	if len(opened) != 1 {
		t.Fatalf("stream opens = %d, want 1", len(opened))
	}

	got := make([]byte, len(data))
	if n, err := item.buf.ReadAt(got, 0); err != nil || n != len(got) || !bytes.Equal(got, data) {
		t.Fatalf("cached data = %d, %q, %v", n, got, err)
	}
	dl.closeStream()
	if !opened[0].closed {
		t.Fatal("persistent stream was not closed with downloader")
	}
}

func TestDownloaderRepositionsPersistentStreamForDisjointRange(t *testing.T) {
	data := []byte("abcdefgh")
	cache := newQuotaTestCache(t, t.TempDir(), 0)
	item := newQuotaTestItem(t, cache, "entry/video.mkv", int64(len(data)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dls := &Downloaders{ctx: ctx, cancel: cancel, item: item}
	openCount := 0
	dls.openStream = func(_ context.Context, offset, _ int64) (manager.StreamReader, error) {
		openCount++
		return newDFSTestStream(data, offset), nil
	}
	dl := schedulerTestDownloader(dls, 4, int64(len(data)), true)
	defer dl.closeStream()

	if _, err := dl.streamChunk(4, 8, false); err != nil {
		t.Fatal(err)
	}
	if _, err := dl.streamChunk(0, 4, false); err != nil {
		t.Fatal(err)
	}
	if openCount != 1 {
		t.Fatalf("stream opens = %d, want 1", openCount)
	}
}

func TestDownloaderRejectsTruncatedPersistentStream(t *testing.T) {
	cache := newQuotaTestCache(t, t.TempDir(), 0)
	item := newQuotaTestItem(t, cache, "entry/video.mkv", 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dls := &Downloaders{ctx: ctx, cancel: cancel, item: item}
	dls.openStream = func(_ context.Context, offset, _ int64) (manager.StreamReader, error) {
		return newDFSTestStream([]byte("ab"), offset), nil
	}
	dl := schedulerTestDownloader(dls, 0, 4, false)
	defer dl.closeStream()

	written, err := dl.streamChunk(0, 4, false)
	if written != 2 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated chunk = %d, %v", written, err)
	}
}
