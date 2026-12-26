// Package nntptest provides a loopback TLS news server for integration tests.
package nntptest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"hash/crc32"
	"net"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
)

// NZB describes a single 1024-byte article.
const NZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
 <file poster="fixture" date="1" subject="&quot;payload.mkv&quot; [1/1] yEnc (1/1)">
  <groups><group>alt.test</group></groups>
  <segments><segment bytes="1024" number="1">payload@recovery.invalid</segment></segments>
 </file>
</nzb>`

var certOnce sync.Once
var certificate tls.Certificate

const childEnv = "TESSARR_NNTP_TLS_CHILD"

// InChild reports whether this test is in its isolated TLS process.
func InChild(t *testing.T) bool {
	childTest := os.Getenv(childEnv)
	return childTest != "" && (t.Name() == childTest || strings.HasPrefix(t.Name(), childTest+"/"))
}

// Isolate runs the calling top-level test in a child and returns true in the parent.
// SetFallbackRoots changes process-wide trust and cannot be undone. Keep every
// NNTP fixture that needs these roots in its own test process.
func Isolate(t *testing.T) bool {
	t.Helper()
	if InChild(t) {
		return false
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.timeout=80s", "-test.v")
	child.Env = append(os.Environ(), childEnv+"="+t.Name())
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated NNTP TLS fixture failed: %v context=%v\n%s", err, ctx.Err(), output)
	}
	t.Logf("isolated NNTP TLS fixture:\n%s", output)
	return true
}

// Responses controls STAT and BODY replies. By default STAT succeeds and BODY
// returns a synthetic error, so admission tests need no real article.
type Responses struct {
	StatCode     int
	BodyCodes    map[string]int
	ServePayload bool
}

// Start opens a TLS listener and registers shutdown with t.
func Start(t *testing.T, responses Responses) config.UsenetProvider {
	t.Helper()
	if !InChild(t) {
		t.Fatal("call nntptest.Isolate at the top of this test")
	}
	statCode := responses.StatCode
	if statCode == 0 {
		statCode = 223
	}
	t.Setenv("GODEBUG", os.Getenv("GODEBUG")+",x509usefallbackroots=1")
	certOnce.Do(func() {
		server := httptest.NewTLSServer(nil)
		defer server.Close()
		certificate = server.TLS.Certificates[0]
		roots := x509.NewCertPool()
		roots.AddCert(server.Certificate())
		x509.SetFallbackRoots(roots)
	})
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	var mu sync.Mutex
	connections := make(map[net.Conn]bool)
	closed := false
	workers.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if closed {
				mu.Unlock()
				_ = conn.Close()
				return
			}
			connections[conn] = true
			mu.Unlock()
			workers.Go(func() {
				defer func() { _ = conn.Close(); mu.Lock(); delete(connections, conn); mu.Unlock() }()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				protocol := textproto.NewConn(conn)
				if protocol.PrintfLine("200 local recovery fixture") != nil {
					return
				}
				for {
					line, err := protocol.ReadLine()
					if err != nil {
						return
					}
					fields := strings.Fields(line)
					if len(fields) == 0 {
						return
					}
					switch strings.ToUpper(fields[0]) {
					case "STAT":
						if statCode == 223 {
							err = protocol.PrintfLine("223 0 %s", fields[len(fields)-1])
						} else {
							err = protocol.PrintfLine("%d synthetic probe failure", statCode)
						}
					case "DATE":
						err = protocol.PrintfLine("111 20260101000000")
					case "BODY":
						id := fields[len(fields)-1]
						if responses.ServePayload && id == "<payload@recovery.invalid>" {
							if protocol.PrintfLine("222 0 %s body", id) != nil {
								return
							}
							writer := protocol.DotWriter()
							if _, err = writer.Write(article); err != nil {
								return
							}
							err = writer.Close()
							break
						}
						code := responses.BodyCodes[strings.Trim(id, "<>")]
						if code == 0 {
							code = 500
						}
						err = protocol.PrintfLine("%d synthetic header failure", code)
					case "QUIT":
						_ = protocol.PrintfLine("205 bye")
						return
					default:
						err = protocol.PrintfLine("500 unexpected fixture command")
					}
					if err != nil {
						return
					}
				}
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		closed = true
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
		workers.Wait()
	})

	return config.UsenetProvider{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, SSL: true, MaxConnections: 1}
}

// The yEnc encoding of 'A' is 'k'. Use a nonzero body to catch empty or
// preallocated output even if the resulting file has the expected length.
var article = []byte(fmt.Sprintf(
	"=ybegin part=1 line=128 size=1024 name=payload.mkv\r\n=ypart begin=1 end=1024\r\n%s=yend size=1024 part=1 pcrc32=%08x\r\n",
	strings.Repeat(strings.Repeat("k", 128)+"\r\n", 8),
	crc32.ChecksumIEEE([]byte(strings.Repeat("A", 1024))),
))
