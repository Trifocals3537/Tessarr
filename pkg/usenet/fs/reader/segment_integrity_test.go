package reader

import (
	"context"
	"errors"
	"io"
	"testing"

	appConfig "github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/rs/zerolog"
)

func TestDestinationFailureStopsRetriesButAllowsNextRead(t *testing.T) {
	cache := newIntegrityTestCache(t, SegmentMeta{MessageID: "fixture", Bytes: 4, EndOffset: 3})
	calls := 0
	cfg := Config{MaxConnections: 1, MaxRetries: 2, RetryDelay: 1}
	cfg.RecoveredArticle = func(_ context.Context, _ SegmentMeta, dst io.Writer) (bool, error) {
		calls++
		if calls == 1 {
			return false, customerror.NewDestinationWriteError(io.ErrShortWrite)
		}
		_, err := io.WriteString(dst, "good")
		return true, err
	}
	sf := NewSegmentFetcher(t.Context(), nil, cache, cfg, &ReaderStats{}, zerolog.Nop())
	defer sf.Close()
	if err := sf.EnsureSegments(t.Context(), 0, 0, 0); !errors.Is(err, io.ErrShortWrite) || calls != 1 || cache.GetState(0) != StateEmpty {
		t.Fatalf("first read: %v, calls=%d, state=%v", err, calls, cache.GetState(0))
	}
	if err := sf.EnsureSegments(t.Context(), 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if data, ok := cache.Get(0); !ok || string(data) != "good" || calls != 2 {
		t.Fatalf("second read: %q, ok=%v, calls=%d", data, ok, calls)
	}
}

func TestSegmentWriterCommitsOnlyCompleteSlice(t *testing.T) {
	cache := newIntegrityTestCache(t, SegmentMeta{
		MessageID:        "segment-1",
		Bytes:            3,
		StartOffset:      0,
		EndOffset:        2,
		SegmentDataStart: 2,
	})
	writer := cache.StreamWriter(0)
	if writer == nil {
		t.Fatal("StreamWriter returned nil")
	}
	if n, err := writer.Write([]byte("xxabc-padding")); err != nil || n != len("xxabc-padding") {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if err := writer.Finalize(); err != nil {
		t.Fatalf("Finalize error = %v", err)
	}
	if state := cache.GetState(0); state != StateOnDisk {
		t.Fatalf("state = %s, want OnDisk", state)
	}
	data, ok := cache.Get(0)
	if !ok || string(data) != "abc" {
		t.Fatalf("cached data = %q, ok=%v; want abc", data, ok)
	}
}

func TestSegmentWriterRejectsIncompleteSlice(t *testing.T) {
	cache := newIntegrityTestCache(t, SegmentMeta{
		MessageID:   "segment-1",
		Bytes:       5,
		StartOffset: 0,
		EndOffset:   4,
	})
	writer := cache.StreamWriter(0)
	if writer == nil {
		t.Fatal("StreamWriter returned nil")
	}
	if _, err := writer.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Finalize(); !errors.Is(err, errIncompleteSegment) {
		t.Fatalf("Finalize error = %v, want incomplete-segment error", err)
	}
	if state := cache.GetState(0); state == StateOnDisk {
		t.Fatal("incomplete segment was published as OnDisk")
	}
	if _, ok := cache.Get(0); ok {
		t.Fatal("incomplete segment became readable")
	}
}

func newIntegrityTestCache(t *testing.T, segment SegmentMeta) *SegmentCache {
	t.Helper()
	appConfig.SetConfigPath(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	config := DefaultConfig()
	config.DiskPath = t.TempDir()
	cache, err := NewSegmentCache(ctx, []SegmentMeta{segment}, config, &ReaderStats{}, zerolog.Nop())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := cache.Close(); err != nil {
			t.Errorf("close cache: %v", err)
		}
	})
	return cache
}
