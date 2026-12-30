package storage

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
)

func TestCompactFailedReadsAtCapacity(t *testing.T) {
	base := func(i int) FailedReadRange {
		return FailedReadRange{InfoHash: "source", FileName: fmt.Sprint(i), FileID: "id", Length: 65536}
	}
	var h EntryHealth
	for i := 0; i < 32; i++ {
		f := base(i)
		addFailedRead(&h, f)
		f.Length = 4096
		addFailedRead(&h, f)
	}
	if len(h.FailedReads) != maxFailedReadRanges {
		t.Fatal("fixture")
	}
	before := slices.Clone(h.FailedReads)
	addFailedRead(&h, base(32))
	if len(h.FailedReads) != 33 || h.FailedReadsIncomplete {
		t.Fatal("rejected redundant coverage")
	}
	for i := 0; i < 33; i++ {
		if !slices.Contains(h.FailedReads, base(i)) {
			t.Fatalf("missing %d", i)
		}
	}
	h = EntryHealth{FailedReads: before, FailedReadsIncomplete: true}
	addFailedRead(&h, base(33))
	if !h.FailedReadsIncomplete {
		t.Fatal("older overflow incorrectly cleared")
	}
}

func TestCompactFailedReadsBoundaries(t *testing.T) {
	f := FailedReadRange{InfoHash: "a", FileName: "file", FileID: "v", Offset: 10, Length: 10}
	buf := []FailedReadRange{f}
	for i := 1; i < maxFailedReadRanges; i++ {
		buf = append(buf, FailedReadRange{InfoHash: "x", FileName: fmt.Sprint(i), FileID: "v", Length: 1})
	}
	for _, tc := range []struct {
		name                       string
		start, length, first, want int64
	}{
		{"adjacent", 20, 3, 10, 13},
		{"overlap", 15, 8, 10, 13},
		{"contained", 11, 2, 10, 10},
		{"prefix", 2, 9, 2, 18},
		{"gap", 21, 6, 0, 0},
		{"exact limit", 20, (1 << 20) - 10, 10, 1 << 20},
		{"one byte over", 20, (1 << 20) - 9, 0, 0},
		{"invalid", math.MaxInt64, 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := EntryHealth{FailedReads: slices.Clone(buf)}
			next := f
			next.Offset = tc.start
			next.Length = tc.length
			addFailedRead(&h, next)
			if tc.want == 0 {
				if !h.FailedReadsIncomplete || !slices.Equal(h.FailedReads, buf) {
					t.Fatal("overflow changed evidence")
				}
				return
			}
			want := f
			want.Offset = tc.first
			want.Length = tc.want
			if h.FailedReadsIncomplete || !slices.Contains(h.FailedReads, want) || len(h.FailedReads) != maxFailedReadRanges {
				t.Fatal("incorrect coverage")
			}
		})
	}
	for i := 0; i < 4; i++ {
		next := f
		next.Length = 1
		switch i {
		case 0:
			next.FileID = "new"
		case 1:
			next.InfoHash = "other"
		case 2:
			next.FileName = "other"
		case 3:
			next.FileID = ""
		}
		h := EntryHealth{FailedReads: slices.Clone(buf)}
		addFailedRead(&h, next)
		if !h.FailedReadsIncomplete || !slices.Equal(h.FailedReads, buf) {
			t.Fatalf("joined different files at %d", i)
		}
	}
}

func TestCompactFailedReadsPreservesStoredEvidence(t *testing.T) {
	s := newMainLifecycleTestStorage(t)
	span := func(start int64) FailedReadRange {
		return FailedReadRange{InfoHash: "source", FileName: "file", FileID: "version", Offset: start, Length: 10}
	}
	// An incoming read can bridge two ranges in an existing record.
	// Older evidence gaps must survive the save.
	for _, incomplete := range []bool{false, true} {
		name := fmt.Sprint("entry-", incomplete)
		h := &EntryHealth{EntryName: name, Dirty: true, DirtyRevision: 64, FailedReadsIncomplete: incomplete}
		for i := range maxFailedReadRanges {
			h.FailedReads = append(h.FailedReads, span(int64(i)*20))
		}
		if err := s.SaveEntryHealth(h); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordFailedRead(name, config.ProtocolNZB, "read_failure:timeout", span(10)); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetEntryHealth(name)
		if err != nil {
			t.Fatal(err)
		}
		merged := span(0)
		merged.Length = 30
		want := append([]FailedReadRange{merged}, h.FailedReads[2:]...)
		if !got.Dirty || got.DirtyRevision != 65 || got.FailedReadsIncomplete != incomplete || !slices.Equal(got.FailedReads, want) {
			t.Fatalf("unexpected persisted evidence: %+v", got)
		}
	}
}

func TestCompactFailedReadsRejectsInvalidStoredRange(t *testing.T) {
	h := EntryHealth{}
	for i := range maxFailedReadRanges {
		addFailedRead(&h, FailedReadRange{InfoHash: "source", FileName: "file", FileID: "version", Offset: int64(i), Length: 1})
	}
	h.FailedReads[7].Offset = math.MaxInt64
	before := slices.Clone(h.FailedReads)
	addFailedRead(&h, FailedReadRange{InfoHash: "other", FileName: "other", FileID: "v", Length: 1})
	if !h.FailedReadsIncomplete || !slices.Equal(h.FailedReads, before) {
		t.Fatal("invalid stored range changed evidence")
	}
}
