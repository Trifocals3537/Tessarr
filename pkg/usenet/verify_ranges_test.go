package usenet

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/customerror"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/internal/nntp"
	"github.com/Trifocals3537/tessarr/pkg/storage"
	"github.com/Trifocals3537/tessarr/pkg/usenet/fs/reader"
	"github.com/puzpuzpuz/xsync/v4"
)

type exactRangeReaderFunc func(context.Context, []byte, int64) (int, error)

type playbackWriter struct {
	bytes.Buffer
	firstWrite int
}

func (w *playbackWriter) Write(p []byte) (int, error) {
	if w.firstWrite == 0 {
		w.firstWrite = len(p)
	}
	return w.Buffer.Write(p)
}

func (f exactRangeReaderFunc) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	return f(ctx, p, off)
}

func TestExactFailedRangesRejectIncompleteAndCanceledReads(t *testing.T) {
	for _, tt := range []struct {
		name string
		n    int
		err  error
		want error
	}{
		{"short EOF", 3, io.EOF, io.ErrUnexpectedEOF}, {"short nil", 3, nil, io.ErrUnexpectedEOF},
		{"full EOF", 4, io.EOF, nil}, {"transport", 4, context.DeadlineExceeded, context.DeadlineExceeded},
		{"missing", 0, &nntp.Error{Type: nntp.ErrorTypeArticleNotFound, Code: 430}, customerror.UsenetSegmentMissingError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := verifyExactRange(context.Background(), exactRangeReaderFunc(func(context.Context, []byte, int64) (int, error) { return tt.n, tt.err }), 100, 96, 4)
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v want %v", err, tt.want)
			}
		})
	}
	reader := exactRangeReaderFunc(func(context.Context, []byte, int64) (int, error) { t.Fatal("invalid range read"); return 0, nil })
	for _, r := range [][2]int64{{-1, 1}, {0, 0}, {99, 2}, {1<<63 - 1, 2}} {
		if err := verifyExactRange(context.Background(), reader, 100, r[0], r[1]); err == nil {
			t.Fatalf("invalid range accepted: %v", r)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := verifyExactRange(ctx, reader, 100, 1, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation ignored: %v", err)
	}
}

func TestExactFailedRangeUsesBoundedChunks(t *testing.T) {
	var offsets []int64
	maximum := 0
	reader := exactRangeReaderFunc(func(_ context.Context, p []byte, off int64) (int, error) {
		offsets = append(offsets, off)
		maximum = max(maximum, len(p))
		return len(p), nil
	})
	if err := verifyExactRange(context.Background(), reader, 300000, 1024, 200000); err != nil {
		t.Fatal(err)
	}
	if maximum > 64*1024 || len(offsets) != 4 || offsets[0] != 1024 {
		t.Fatalf("unbounded/wrong range: %d %v", maximum, offsets)
	}
}

func TestValidHeadDoesNotHideTransportFailure(t *testing.T) {
	head := paddedVerificationHead([]byte{0x1a, 0x45, 0xdf, 0xa3})
	if err := verificationError("video.mkv", head, io.ErrUnexpectedEOF); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("transport failure hidden: %v", err)
	}
}

func TestHealthNNTPProofBindsProviderAccount(t *testing.T) {
	provider := config.UsenetProvider{Host: "fixture", Port: 563, SSL: true, Username: "first-user", Password: "first-password"}
	before := repairAccountsFingerprint([]config.UsenetProvider{provider})
	for _, changed := range []config.UsenetProvider{
		{Host: provider.Host, Port: provider.Port, SSL: true, Username: "second-user", Password: provider.Password},
		{Host: provider.Host, Port: provider.Port, SSL: true, Username: provider.Username, Password: "second-password"},
		{Host: "second-host", Port: provider.Port, SSL: true, Username: provider.Username, Password: provider.Password},
	} {
		if got := repairAccountsFingerprint([]config.UsenetProvider{changed}); got == before {
			t.Fatal("provider/account change reused proof")
		}
	}
	if strings.Contains(before, provider.Password) || strings.Contains(before, provider.Username) {
		t.Fatal("account credentials exposed in proof")
	}
}

func TestRangeRecheckThroughProductionNNTPReader(t *testing.T) {
	// Fallback roots are process-global and set once. Isolate the fixture CA;
	// production TLS verification and authentication policy remain enabled.
	cmd := exec.Command(os.Args[0], "-test.run=^TestRangeNNTPReaderHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "TESSARR_RANGE_NNTP_HELPER=1", "GODEBUG=x509usefallbackroots=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("production reader fixture: %v %s", err, out)
	}
}

func TestRangeNNTPReaderHelper(t *testing.T) {
	if os.Getenv("TESSARR_RANGE_NNTP_HELPER") != "1" {
		return
	}
	defer logger.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	template.DNSNames = []string{"localhost"} // Backup provider on the same test listener.
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	x509.SetFallbackRoots(roots)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	head := bytes.Repeat([]byte{0xab}, 716800)
	copy(head, []byte{0x1a, 0x45, 0xdf, 0xa3})
	const crcID = "checksum@fixture"
	const backupID = "backup@fixture"
	var backupRequests int
	bodies := map[string][]byte{"head@fixture": head, "tail@fixture": bytes.Repeat([]byte{0xcd}, 700), "short@fixture": bytes.Repeat([]byte{0xef}, 398336), "garbage@fixture": bytes.Repeat([]byte{0xa0}, 716800)}
	bodyAttempts := make(map[string]int)
	var mu sync.Mutex
	var connections sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go func() {
				defer connections.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
				p := textproto.NewConn(conn)
				_ = p.PrintfLine("200 fixture ready")
				for {
					command, err := p.ReadLine()
					if err != nil {
						return
					}
					parts := strings.Fields(command)
					if len(parts) == 0 {
						return
					}
					id := ""
					if len(parts) > 1 {
						id = strings.Trim(parts[1], "<>")
					}
					switch parts[0] {
					case "STAT":
						_ = p.PrintfLine("223 0 <%s>", id)
					case "BODY":
						mu.Lock()
						bodyAttempts[id]++
						backup := conn.(*tls.Conn).ConnectionState().ServerName == "localhost"
						if backup {
							backupRequests++
						}
						badChecksum := (id == crcID && bodyAttempts[id] == 1) || (id == backupID && !backup)
						data := append([]byte(nil), bodies[id]...)
						mu.Unlock()
						if data == nil {
							_ = p.PrintfLine("430 missing")
							continue
						}
						_ = p.PrintfLine("222 0 <%s> body follows", id)
						w := p.DotWriter()
						body := encodeRangeFixtureYenc(data)
						if badChecksum {
							body = bytes.Replace(body, []byte("kkkk"), []byte("kkkl"), 1)
						}
						_, _ = w.Write(body)
						_ = w.Close()
					case "ARTICLE":
						_ = p.PrintfLine("430 missing")
					case "QUIT":
						_ = p.PrintfLine("205 bye")
						return
					case "DATE":
						_ = p.PrintfLine("111 20261025000000")
					default:
						_ = p.PrintfLine("500 unsupported")
					}
				}
			}()
		}
	}()
	host, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	root := t.TempDir()
	if err := config.SetConfigPath(root); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Debrids: []config.Debrid{{Name: "realdebrid", APIKey: "fixture"}}, Usenet: config.Usenet{DiskBufferPath: filepath.Join(root, "streams"), Providers: []config.UsenetProvider{{Host: host, Port: port, SSL: true, MaxConnections: 2}}}}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(root, "config.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	config.Reset()
	config.Get()
	u := newMetadataTestUsenet(t)
	client, err := nntp.NewClient(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	u.nntp = client
	defer func() { _ = u.Close(); _ = listener.Close(); <-acceptDone; connections.Wait() }()
	t.Run("header probe then playback", func(t *testing.T) {
		connections, prefetch := u.maxConnections, u.prefetchSize
		u.maxConnections, u.prefetchSize = 2, 16<<20
		defer func() { u.maxConnections, u.prefetchSize = connections, prefetch }()
		const chunk = 128 << 10
		file := storage.NZBFile{NzbID: testNZBID, Name: "probe.mkv", Size: 4 * chunk}
		var want []byte
		mu.Lock()
		for i := range 4 {
			id := "probe-" + strconv.Itoa(i) + "@fixture"
			bodies[id] = bytes.Repeat([]byte{byte(i + 1)}, chunk)
			want = append(want, bodies[id]...)
			file.Segments = append(file.Segments, storage.NZBSegment{
				MessageID: id, Number: i + 1, Bytes: chunk,
				StartOffset: int64(i * chunk), EndOffset: int64((i+1)*chunk - 1),
			})
		}
		mu.Unlock()
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
		var got playbackWriter
		const head = 16 << 10
		if err := u.Stream(t.Context(), testNZBID, file.Name, 0, head-1, &got); err != nil || !bytes.Equal(got.Bytes(), want[:head]) {
			t.Fatalf("header read: %v, bytes %d", err, got.Len())
		}
		key := fsKey(testNZBID, file.Name)
		entry, ok := u.fs.Load(key)
		if !ok || entry.playback.Load() {
			t.Fatal("expected a reusable probe reader")
		}
		attempts := func(i int) int {
			mu.Lock()
			defer mu.Unlock()
			return bodyAttempts[file.Segments[i].MessageID]
		}
		if attempts(0) != 1 || attempts(1)+attempts(2)+attempts(3) != 0 {
			t.Fatal("probe fetched unrequested articles")
		}
		// DFS skipped the cached first 16 KiB of a 32 KiB header probe.
		// The remaining range is adjacent but still an inspection.
		if err := u.Stream(reader.WithoutReadAhead(t.Context()), testNZBID, file.Name, head, 2*head-1, io.Discard); err != nil || entry.playback.Load() {
			t.Fatalf("overlapping header promoted to playback: %v", err)
		}
		// An interleaved seek by a second viewer must not obscure the
		// original viewer's adjacent range or trigger its own read-ahead.
		if err := u.Stream(t.Context(), testNZBID, file.Name, 3*head, 4*head-1, io.Discard); err != nil || entry.playback.Load() {
			t.Fatalf("independent short read: %v", err)
		}
		// The next adjacent range must restore the full playback window
		// even though the first article is still cached.
		if err := u.Stream(t.Context(), testNZBID, file.Name, head, 2*head-1, &got); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for attempts(3) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if !entry.playback.Load() || attempts(3) != 1 {
			t.Fatal("sequential ranges did not restore read-ahead")
		}
		if err := u.Stream(t.Context(), testNZBID, file.Name, file.Size-head, file.Size-1, io.Discard); err != nil {
			t.Fatal(err)
		}
		got.firstWrite = 0
		if err := u.Stream(t.Context(), testNZBID, file.Name, 2*head, file.Size-1, &got); err != nil || !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("playback after probe: %v, bytes %d", err, got.Len())
		}
		if got.firstWrite != chunk-2*head {
			t.Fatalf("first playback write = %d, want the cached article remainder", got.firstWrite)
		}
		for i := range 4 {
			if attempts(i) != 1 {
				t.Fatalf("article %d requested %d times", i, attempts(i))
			}
		}
	})
	t.Run("healthy backup overwrites staged corrupt bytes", func(t *testing.T) {
		testCfg := cfg
		testCfg.Usenet.Providers = []config.UsenetProvider{
			cfg.Usenet.Providers[0],
			{Host: "localhost", Port: port, SSL: true, MaxConnections: 1, Backup: true},
		}
		client, err := nntp.NewClient(&testCfg)
		if err != nil {
			t.Fatal(err)
		}
		u := newMetadataTestUsenet(t)
		u.nntp, u.maxConnections = client, 1
		// More than one copy buffer, so corrupt bytes reach the staging
		// slot before the checksum at the end of the article is verified.
		const size = 160 << 10
		want := bytes.Repeat([]byte("A"), size)
		mu.Lock()
		bodies[backupID] = want
		mu.Unlock()
		file := storage.NZBFile{NzbID: testNZBID, Name: "backup.bin", Size: size, Segments: []storage.NZBSegment{
			{MessageID: backupID, Number: 1, Bytes: size, EndOffset: size - 1},
		}}
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			var got bytes.Buffer
			if err := u.Stream(t.Context(), testNZBID, file.Name, 0, size-1, &got); err != nil || !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("read %d: %d bytes, err = %v", i, got.Len(), err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if bodyAttempts[backupID] != 2 || backupRequests != 1 {
			t.Fatalf("expected one primary and one backup request, got %d total, %d backup", bodyAttempts[backupID], backupRequests)
		}
	})
	t.Run("bad checksum never reaches a reader", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		u.failureNow = func() time.Time { return now }
		u.failedFiles = xsync.NewMap[string, *failedFileState]()
		u.maxConnections = 1
		mu.Lock()
		bodies[crcID] = []byte("AAAA")
		mu.Unlock()
		file := storage.NZBFile{NzbID: testNZBID, Name: "checksum.bin", Size: 4, Segments: []storage.NZBSegment{
			{MessageID: crcID, Number: 1, Bytes: 4, EndOffset: 3},
		}}
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		err := u.Stream(t.Context(), testNZBID, file.Name, 0, 3, &got)
		if nntp.ArticleUnavailableReasonOf(err) != nntp.ArticleInvalidPayload || got.Len() != 0 {
			t.Fatalf("first read = %q, %v", got.Bytes(), err)
		}
		var deferred *customerror.DeferredArticleFailure
		if err := u.EnsureStreamReady(t.Context(), testNZBID, file.Name); !errors.As(err, &deferred) {
			t.Fatalf("checksum failure did not enter cooldown: %v", err)
		}
		now = now.Add(failedFileInitialBackoff)
		if err := u.EnsureStreamReady(t.Context(), testNZBID, file.Name); err != nil {
			t.Fatal(err)
		}
		if err := u.Stream(t.Context(), testNZBID, file.Name, 0, 3, &got); err != nil || got.String() != "AAAA" {
			t.Fatalf("restored read = %q, %v", got.Bytes(), err)
		}
		mu.Lock()
		defer mu.Unlock()
		if bodyAttempts[crcID] != 2 {
			t.Fatalf("got %d requests, want one failed fetch and one recovery probe", bodyAttempts[crcID])
		}
	})
	t.Run("retained reader recovery", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		u.failureNow = func() time.Time { return now }
		u.failedFiles = xsync.NewMap[string, *failedFileState]()
		// One foreground connection means no unrelated read-ahead requests.
		u.maxConnections = 1
		const headID = "cooldown-head@fixture"
		const tailID = "cooldown-tail@fixture"
		head := bytes.Repeat([]byte{0x12}, 16)
		tail := bytes.Repeat([]byte{0x34}, 16)
		mu.Lock()
		bodies[headID] = head
		mu.Unlock()
		attempts := func(id string) int {
			mu.Lock()
			defer mu.Unlock()
			return bodyAttempts[id]
		}
		file := storage.NZBFile{NzbID: testNZBID, Name: "cooldown.bin", Size: 32, Segments: []storage.NZBSegment{
			{MessageID: headID, Number: 1, Bytes: 16, EndOffset: 15},
			{MessageID: tailID, Number: 2, Bytes: 16, StartOffset: 16, EndOffset: 31},
		}}
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		var got bytes.Buffer
		if err := u.Stream(ctx, testNZBID, file.Name, 0, 31, &got); nntp.ArticleUnavailableReasonOf(err) != nntp.ArticleAbsent || got.Len() != 0 {
			t.Fatalf("initial multi-segment failure = %v, wrote %d", err, got.Len())
		}
		key := fsKey(testNZBID, file.Name)
		state, ok := u.failedFiles.Load(key)
		if !ok || state.failedOffset != 16 || attempts(headID) != 1 || attempts(tailID) != 1 {
			t.Fatalf("initial failure did not identify the actual failed article")
		}
		entry, ok := u.fs.Load(key)
		if !ok {
			t.Fatal("reader was not retained")
		}
		base, _, err := entry.getOrCreateReader()
		if err != nil {
			t.Fatal(err)
		}
		// A read already admitted before quarantine may see the same shared
		// failed slot. It must not turn that cached fetch into new evidence.
		initialRevision, initialRetry := state.revision, state.retryAfter
		now = now.Add(30 * time.Second)
		var probeByte [1]byte
		_, cachedErr := base.ReadAtContext(ctx, probeByte[:], 16)
		if !u.recordFailedFile(key, 16, cachedErr) || state.revision != initialRevision || !state.retryAfter.Equal(initialRetry) || attempts(tailID) != 1 {
			t.Fatalf("cached segment observation extended quarantine: %v", cachedErr)
		}
		var deferred *customerror.DeferredArticleFailure
		if err := u.EnsureStreamReady(ctx, testNZBID, file.Name); !errors.As(err, &deferred) || attempts(tailID) != 1 {
			t.Fatalf("cooldown was not a deferred result: %v", err)
		}
		now = initialRetry
		if err := u.EnsureStreamReady(ctx, testNZBID, file.Name); errors.As(err, &deferred) || nntp.ArticleUnavailableReasonOf(err) != nntp.ArticleAbsent || attempts(tailID) != 2 {
			t.Fatalf("first allowed probe did not fetch failed article again: %v", err)
		}
		if state.failures != 2 || !state.retryAfter.Equal(now.Add(5*time.Minute)) {
			t.Fatal("fresh absence did not advance the recovery backoff")
		}
		probeRevision, probeRetry, probeCause := state.revision, state.retryAfter, state.cause
		now = now.Add(30 * time.Second)
		_, cachedProbeErr := base.ReadAtContext(ctx, probeByte[:], 16)
		// Both the old observation and a copy of the new probe failure
		// are delayed reports, not additional upstream fetches.
		for _, replay := range []error{cachedErr, cachedProbeErr} {
			if !u.recordFailedFile(key, 16, replay) || state.revision != probeRevision ||
				!state.retryAfter.Equal(probeRetry) || state.cause != probeCause || attempts(tailID) != 2 {
				t.Fatalf("replayed observation replaced the fresh probe failure: %v", replay)
			}
		}
		mu.Lock()
		bodies[tailID] = tail
		mu.Unlock()
		now = probeRetry
		if err := u.EnsureStreamReady(ctx, testNZBID, file.Name); err != nil || attempts(tailID) != 3 {
			t.Fatalf("restored article was not fetched: %v", err)
		}
		if current, _ := u.fs.Load(key); current != entry {
			t.Fatal("recovery discarded the shared reader")
		}
		if err := u.Stream(ctx, testNZBID, file.Name, 0, 31, &got); err != nil || !bytes.Equal(got.Bytes(), append(head, tail...)) || attempts(headID) != 1 || attempts(tailID) != 3 {
			t.Fatalf("restored complete stream did not reuse valid cache: %v", err)
		}
	})
	t.Run("out-of-order failure observations", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		u.failureNow = func() time.Time { return now }
		u.failedFiles = xsync.NewMap[string, *failedFileState]()
		u.maxConnections = 1
		const firstID = "out-of-order-first@fixture"
		const secondID = "out-of-order-second@fixture"
		first := bytes.Repeat([]byte{0x51}, 16)
		second := bytes.Repeat([]byte{0x52}, 16)
		attempts := func(id string) int {
			mu.Lock()
			defer mu.Unlock()
			return bodyAttempts[id]
		}
		file := storage.NZBFile{NzbID: testNZBID, Name: "out-of-order.bin", Size: 32, Segments: []storage.NZBSegment{
			{MessageID: firstID, Number: 1, Bytes: 16, EndOffset: 15},
			{MessageID: secondID, Number: 2, Bytes: 16, StartOffset: 16, EndOffset: 31},
		}}
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		var deferred *customerror.DeferredArticleFailure
		firstErr := u.Stream(ctx, testNZBID, file.Name, 0, 0, io.Discard)
		if nntp.ArticleUnavailableReasonOf(firstErr) != nntp.ArticleAbsent || errors.As(firstErr, &deferred) || attempts(firstID) != 1 {
			t.Fatalf("first failed fetch: %v", firstErr)
		}
		key := fsKey(testNZBID, file.Name)
		entry, ok := u.fs.Load(key)
		if !ok {
			t.Fatal("shared reader was not retained")
		}
		base, _, err := entry.getOrCreateReader()
		if err != nil {
			t.Fatal(err)
		}
		// Model another caller admitted before the first failure was fenced.
		now = now.Add(30 * time.Second)
		var probeByte [1]byte
		_, secondErr := base.ReadAtContext(ctx, probeByte[:], 16)
		if nntp.ArticleUnavailableReasonOf(secondErr) != nntp.ArticleAbsent || u.recordFailedFile(key, 16, secondErr) ||
			attempts(secondID) != 1 {
			t.Fatalf("second failed fetch: %v", secondErr)
		}
		state, ok := u.failedFiles.Load(key)
		if !ok || state.failedOffset != 16 {
			t.Fatal("second failure did not replace the first recovery target")
		}
		revision, retryAfter, newerCause := state.revision, state.retryAfter, state.cause
		now = now.Add(30 * time.Second)
		if !u.recordFailedFile(key, 0, firstErr) || state.failedOffset != 16 || state.revision != revision ||
			state.cause != newerCause || !state.retryAfter.Equal(retryAfter) || attempts(firstID) != 1 {
			t.Fatal("A -> B -> A replay changed the newer failure or created new evidence")
		}
		mu.Lock()
		bodies[secondID] = second
		mu.Unlock()
		now = retryAfter
		if err := u.EnsureStreamReady(ctx, testNZBID, file.Name); err != nil || attempts(secondID) != 2 || attempts(firstID) != 1 {
			t.Fatalf("newer offset was not recovered independently: %v", err)
		}
		// The older segment still has its original failed slot. It must
		// remain recoverable even though that observation was consumed.
		if err := u.Stream(ctx, testNZBID, file.Name, 0, 0, io.Discard); !errors.As(err, &deferred) || attempts(firstID) != 1 {
			t.Fatalf("old cached slot was reported as fresh: %v", err)
		}
		state, ok = u.failedFiles.Load(key)
		if !ok || state.failedOffset != 0 || !state.retryAfter.Equal(now) {
			t.Fatal("old cached slot was not immediately eligible for a real probe")
		}
		mu.Lock()
		bodies[firstID] = first
		mu.Unlock()
		if err := u.EnsureStreamReady(ctx, testNZBID, file.Name); err != nil || attempts(firstID) != 2 {
			t.Fatalf("older article did not recover: %v", err)
		}
		var got bytes.Buffer
		if err := u.Stream(ctx, testNZBID, file.Name, 0, 31, &got); err != nil || !bytes.Equal(got.Bytes(), append(first, second...)) ||
			attempts(firstID) != 2 || attempts(secondID) != 2 {
			t.Fatalf("full stream did not recover through the retained reader: %v", err)
		}
	})
	file := storage.NZBFile{NzbID: testNZBID, Name: "video.mkv", Size: 717500, FileType: storage.NZBFileTypeMedia, Segments: []storage.NZBSegment{{Number: 1, MessageID: "head@fixture", Bytes: 716800, StartOffset: 0, EndOffset: 716799}, {Number: 2, MessageID: "tail@fixture", Bytes: 700, StartOffset: 716800, EndOffset: 717499}}}
	save := func() {
		t.Helper()
		if err := u.nzbStorage.AddNZB(&storage.NZB{ID: testNZBID, Name: "fixture", Files: []storage.NZBFile{file}}); err != nil {
			t.Fatal(err)
		}
	}
	save()
	rangeToCheck := []storage.FailedReadRange{{InfoHash: testNZBID, FileName: file.Name, Offset: 717000, Length: 500}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := u.VerifyFileRanges(ctx, testNZBID, file.Name, rangeToCheck); err != nil {
		t.Fatalf("valid tail failed: %v", err)
	}
	mu.Lock()
	delete(bodies, "tail@fixture")
	mu.Unlock()
	if err := u.CheckFile(ctx, testNZBID, file.Name); err != nil {
		t.Fatalf("fixture STAT should succeed: %v", err)
	}
	if err := u.VerifyFileRanges(ctx, testNZBID, file.Name, rangeToCheck); !errors.Is(err, customerror.UsenetSegmentMissingError) {
		t.Fatalf("missing tail accepted despite valid head/STAT: %v", err)
	}
	mu.Lock()
	bodies["tail@fixture"] = bytes.Repeat([]byte{0xcd}, 700)
	mu.Unlock()
	if err := u.VerifyFileRanges(ctx, testNZBID, file.Name, rangeToCheck); err != nil {
		t.Fatalf("restored failed range not recovered: %v", err)
	}
	before, _ := u.FileRepairFingerprint(testNZBID, file.Name)
	file.Segments[0].MessageID = "short@fixture"
	save()
	after, _ := u.FileRepairFingerprint(testNZBID, file.Name)
	if before == after {
		t.Fatal("metadata change did not invalidate progress")
	}
	if err := u.CheckFile(ctx, testNZBID, file.Name); err != nil {
		t.Fatalf("short article STAT should succeed: %v", err)
	}
	if err := u.VerifyFileRanges(ctx, testNZBID, file.Name, rangeToCheck); nntp.ArticleUnavailableReasonOf(err) != nntp.ArticleIncompleteBody {
		t.Fatalf("CRC-valid short mapped segment did not retain invalid-data reason: %v", err)
	}
	file.Segments[0].MessageID = "garbage@fixture"
	save()
	if err := u.VerifyFileRanges(ctx, testNZBID, file.Name, rangeToCheck); !errors.Is(err, customerror.UsenetCorruptContentError) {
		t.Fatalf("wrong head accepted: %v", err)
	}
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := u.CheckFile(canceled, testNZBID, file.Name); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled availability became healthy: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	closedCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := u.CheckFile(closedCtx, testNZBID, file.Name); err == nil || errors.Is(err, customerror.UsenetSegmentMissingError) {
		t.Fatalf("connection failure not inconclusive: %v", err)
	}
	if err := u.CheckFileAvailability(closedCtx, &file, 100); err != nil {
		t.Fatalf("import availability behavior changed: %v", err)
	}
}

func encodeRangeFixtureYenc(data []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "=ybegin part=1 line=128 size=%d name=fixture.mkv\r\n=ypart begin=1 end=%d\r\n", len(data), len(data))
	column := 0
	for _, v := range data {
		v += 42
		if v == 0 || v == '\r' || v == '\n' || v == '=' {
			b.WriteByte('=')
			v += 64
			column++
		}
		b.WriteByte(v)
		column++
		if column >= 128 {
			b.WriteString("\r\n")
			column = 0
		}
	}
	b.WriteString("\r\n")
	fmt.Fprintf(&b, "=yend size=%d part=1 pcrc32=%08x\r\n", len(data), crc32.ChecksumIEEE(data))
	return b.Bytes()
}
