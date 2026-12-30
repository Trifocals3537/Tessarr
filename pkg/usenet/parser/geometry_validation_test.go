package parser

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Tensai75/nzbparser"
)

func TestParseSourcePreservesNZBMetadataAndOrdering(t *testing.T) {
	const source = `<?xml version="1.0" encoding="ISO-8859-1"?>
	<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><!--fixture-->
	<head><meta type="title">Caf` + "\xe9" + `</meta><meta type="password">a&amp;b</meta></head>
	<file poster="x" date="2" subject="[2/2] &quot;b.mkv&quot; yEnc (1/2)">
	<groups><group>alt.test</group></groups><segments><segment bytes="3" number="2">b2</segment></segments></file>
	<file subject="[1/2] &quot;a.mkv&quot; yEnc (1/1)"><segments><segment bytes="2" number="1">a</segment></segments></file>
	<file subject="[2/2] &quot;b.mkv&quot; yEnc (1/2)"><segments><segment bytes="4" number="1">b1</segment></segments></file>
	</nzb>`
	want, err := nzbparser.ParseString(source)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSource([]byte(source))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("valid input changed: got %+v, err %v, want %+v", got, err, want)
	}
}

func TestMergedNZBArticleIdentity(t *testing.T) {
	// Equal subjects are combined by the XML parser. XML indentation must
	// not turn a repeated article into two competing copies of a segment.
	const part = `<file poster="fixture" date="1" subject="&quot;video.mkv.bin&quot; yEnc (1/1)">
		<groups><group>alt.test</group></groups>
		<segments><segment bytes="%d" number="%d">%s</segment></segments>
	</file>`
	const id = "media@fixture.invalid"
	for _, tc := range []struct {
		name          string
		bytes, number int
		id, reject    string
	}{
		{"identical", 1100, 1, id, ""},
		{"indented", 1100, 1, "\n  " + id + "\r\n", ""},
		{"conflicting article", 1100, 1, "second@fixture.invalid", "duplicate segment number 1"},
		{"conflicting size", 1200, 1, " " + id, "duplicate segment number 1"},
		{"conflicting size without indentation", 1200, 1, id, "duplicate segment number 1"},
		{"reused article", 1100, 2, id + " ", "duplicate message ID for segment 2"},
		{"reused article without indentation", 1100, 2, id, "duplicate message ID for segment 2"},
		{"gap", 1100, 3, "third@fixture.invalid", "expected segment 2, found 3"},
		{"blank", 1100, 2, "\n  ", "empty message ID for segment 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "<nzb>" + fmt.Sprintf(part, 1100, 1, id) + fmt.Sprintf(part, tc.bytes, tc.number, tc.id) + "</nzb>"
			payload := make([]byte, 1024)
			copy(payload, "\x1a\x45\xdf\xa3")
			p := newContentTestParser(t, map[string][]byte{
				"<" + id + ">": encodeContentTestArticle(payload, "video.mkv"),
			})
			nzb, groups, err := p.Parse(t.Context(), "Video.nzb", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Process(t.Context(), nzb, groups)
			if tc.reject != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reject) || strings.Contains(err.Error(), "@fixture.invalid") || len(nzb.Files) != 0 {
					t.Fatalf("expected private diagnostic %q, got %v", tc.reject, err)
				}
				return
			}
			if err != nil || len(result.Files) != 1 || result.TotalSize != 1024 {
				t.Fatalf("expected one complete file: %v", err)
			}
			segments := result.Files[0].Segments
			if len(segments) != 1 || segments[0].MessageID != id || segments[0].Number != 1 || segments[0].EndOffset != 1023 {
				t.Fatal("unexpected segment identity or byte range")
			}
		})
	}
}

func TestSegmentNumberingDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		segments nzbparser.NzbSegments
		want     string
	}{
		{"zero-based", nzbparser.NzbSegments{{Number: 1, Id: "b"}, {Number: 0, Id: "a"}}, ""},
		{"one-based", nzbparser.NzbSegments{{Number: 2, Id: "b"}, {Number: 1, Id: "a"}}, ""},
		{"none", nil, "no segments"},
		{"unexpected starting number", nzbparser.NzbSegments{{Number: 2, Id: "a"}}, "first segment is 2, expected 0 or 1"},
		{"gap", nzbparser.NzbSegments{{Number: 1, Id: "a"}, {Number: 3, Id: "b"}}, "expected segment 2, found 3"},
		{"duplicate number", nzbparser.NzbSegments{{Number: 1, Id: "a"}, {Number: 1, Id: "b"}}, "duplicate segment number 1"},
		{"empty ID", nzbparser.NzbSegments{{Number: 1}}, "empty message ID for segment 1"},
		{"duplicate ID", nzbparser.NzbSegments{{Number: 1, Id: "fixture-secret@example.invalid"}, {Number: 2, Id: "fixture-secret@example.invalid"}}, "duplicate message ID for segment 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := sortAndValidateSegments(tc.segments)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if tc.segments[0].Number >= tc.segments[1].Number {
					t.Fatal("valid segments were not sorted")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "invalid NZB segment numbering: "+tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "fixture-secret@example.invalid") {
				t.Fatalf("diagnostic disclosed a message ID: %v", err)
			}
		})
	}
}
