package nntp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/customerror"
)

type failedDestination struct{ err error }

func (w failedDestination) Write([]byte) (int, error) { return 0, w.err }

func TestStreamBodyFailover(t *testing.T) {
	const id = "<part@fixture.invalid>"
	primary := config.UsenetProvider{Host: "primary", Backbone: "a"}
	backup := config.UsenetProvider{Host: "backup", Backbone: "b", Backup: true}
	diskFailure := errors.New("write to local cache failed")
	for _, tc := range []struct {
		name       string
		writer     io.Writer
		wantErr    error
		badBackup  bool
		wantReason ArticleUnavailableReason
	}{
		{name: "corrupt primary and healthy backup"},
		{name: "both corrupt", badBackup: true, wantReason: ArticleInvalidPayload},
		{name: "local write", writer: failedDestination{diskFailure}, wantErr: diskFailure},
		{name: "closed pipe at destination", writer: failedDestination{io.ErrClosedPipe}, wantErr: io.ErrClosedPipe},
		{name: "deadline at destination", writer: failedDestination{context.DeadlineExceeded}, wantErr: context.DeadlineExceeded},
		{name: "short write", writer: failedDestination{}, wantErr: io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newFailoverTestClient(t, 1, primary, backup)
			attach := func(host string, corrupt bool) *Connection {
				c := articleFallbackConnection(t, "220 0 "+id+" article follows", id, func(body string) string {
					if corrupt {
						return strings.Replace(body, "kkkk", "kkkl", 1)
					}
					return body
				})
				c.address = host
				pool := client.pools[host]
				pool.conns[len(pool.conns)-1].conn = c
				return c
			}
			first := attach(primary.Host, tc.writer == nil)
			second := attach(backup.Host, tc.badBackup)
			var visited []string
			var published string
			err := client.ExecuteWithFailover(t.Context(), func(c *Connection) error {
				visited = append(visited, c.address)
				var staged bytes.Buffer
				dst := tc.writer
				if dst == nil {
					dst = &staged
				}
				_, _, err := c.StreamBodyWithMetadata(id, dst)
				if err == nil {
					published = staged.String()
				}
				return err
			})
			want := []string{primary.Host}
			if tc.writer == nil {
				want = append(want, backup.Host)
			}
			if !slices.Equal(visited, want) || !first.IsClosed() || second.IsClosed() != tc.badBackup {
				t.Errorf("visited %v, closed primary=%t backup=%t, err=%v", visited, first.IsClosed(), second.IsClosed(), err)
			}
			if got := ArticleUnavailableReasonOf(err); got != tc.wantReason {
				t.Errorf("article reason %q, want %q", got, tc.wantReason)
			}
			switch {
			case tc.writer != nil:
				if !errors.Is(err, tc.wantErr) || !customerror.IsDestinationWriteError(err) || IsRetryableError(err) || IsArticleNotFoundError(err) {
					t.Fatalf("destination failure changed: %v", err)
				}
			case tc.badBackup:
				if published != "" || !IsArticleNotFoundError(err) {
					t.Fatalf("invalid data published: %q, err=%v", published, err)
				}
			case err != nil || published != "AAAA":
				t.Fatalf("wanted intact backup data, got %q, err=%v", published, err)
			}
		})
	}
}
