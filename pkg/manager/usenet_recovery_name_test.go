package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/testutil/nntptest"
	"github.com/Trifocals3537/tessarr/pkg/storage"
	"github.com/Trifocals3537/tessarr/pkg/usenet"
	"github.com/rs/zerolog"
)

func TestNZBRecoveryTLSFixturePreservesParentTrust(t *testing.T) {
	if nntptest.InChild(t) {
		m := newNZBRecoveryNameTestManager(t)
		admitRecoveryNameNZB(t, m, "Synthetic.nzb")
		return
	}
	t.Run("before", TestStreamClientRejectsUntrustedTLSByDefault)
	nntptest.Isolate(t)
	t.Run("after", TestStreamClientRejectsUntrustedTLSByDefault)
}

func newNZBRecoveryNameTestManager(t *testing.T, options ...nntptest.Responses) *Manager {
	t.Helper()
	var responses nntptest.Responses
	if len(options) > 0 {
		responses = options[0]
	}
	config.Reset()
	t.Cleanup(config.Reset)
	m := newQueueRecoveryTestManager(t)
	m.config = config.Get()
	m.config.DownloadFolder = t.TempDir()
	m.config.Usenet.DiskBufferPath = t.TempDir()
	m.config.Retries = 0
	m.config.Usenet.Providers = []config.UsenetProvider{nntptest.Start(t, responses)}
	u, err := usenet.New()
	if err != nil {
		t.Fatal(err)
	}
	m.usenet = u
	t.Cleanup(func() {
		if err := u.Close(); err != nil {
			t.Error(err)
		}
	})
	// Admit through the production path while holding execution at the worker
	// boundary. Recovery is exercised explicitly with real local TLS STATs.
	m.jobQueue = NewJobQueueWithCapacity(m.ctx, 1, 8, func(ctx context.Context, _ *Job) { <-ctx.Done() }, m.entryLifecycle)
	m.jobQueue.logger = zerolog.Nop()
	return m
}

func admitRecoveryNameNZB(t *testing.T, m *Manager, filename string) *storage.Entry {
	t.Helper()
	req := NewNZBRequest(filename, m.config.DownloadFolder, []byte(nntptest.NZB), m.arr.GetOrCreate("tv"), config.DownloadActionDownload, "", ImportTypeSABnzbd, true)
	id, err := m.AddNewNZB(m.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := m.queue.GetTorrent(id)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestQueuedNZBRecoveryPreservesCanonicalNameAndOutput(t *testing.T) {
	if nntptest.Isolate(t) {
		return
	}
	for _, tc := range []struct {
		filename, canonical                         string
		stagedOnly, legacyOutput, originalDifferent bool
	}{
		{filename: "Demo.S01E01.WEB.H264.nzb", canonical: "Demo.S01E01.WEB.H264"},
		{filename: "Demo.S01E01.WEB.H264", canonical: "Demo.S01E01.WEB.H264"},
		{filename: "Demo.S01E01.H264.NZB", canonical: "Demo.S01E01.H264", stagedOnly: true},
		{filename: "Demo.nzb.nzb", canonical: "Demo.nzb"},
		{filename: ".nzb.nzb", canonical: ".nzb"},
		{filename: "Demo.S01E01.mkv", canonical: "Demo.S01E01.mkv"},
		{filename: "Demo.S01E01.H264.nzb", canonical: "Demo.S01E01.H264", legacyOutput: true},
		{filename: "Demo.S01E01.H264.nzb", canonical: "Demo.S01E01.H264", originalDifferent: true},
	} {
		t.Run(fmt.Sprintf("%s/staged=%v/legacy=%v/original=%v", tc.filename, tc.stagedOnly, tc.legacyOutput, tc.originalDifferent), func(t *testing.T) {
			m := newNZBRecoveryNameTestManager(t)
			entry := admitRecoveryNameNZB(t, m, tc.filename)
			if entry.Name != tc.canonical {
				t.Fatalf("admitted name=%q, want %q", entry.Name, tc.canonical)
			}
			if tc.legacyOutput {
				entry.OutputName = ""
			}
			if tc.originalDifferent {
				entry.OriginalFilename = tc.filename
			}
			if err := m.queue.Update(entry); err != nil {
				t.Fatal(err)
			}
			if tc.stagedOnly {
				meta, err := m.usenet.GetNZBHeader(entry.InfoHash)
				if err != nil {
					t.Fatal(err)
				}
				meta.Path = ""
				if err := m.usenet.NZBStorage().AddNZB(meta); err != nil {
					t.Fatal(err)
				}
			}
			name, original, output, downloadPath := entry.Name, entry.OriginalFilename, entry.OutputName, entry.DownloadPath()
			before, err := os.Stat(downloadPath)
			if err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(downloadPath, "preserve-existing.txt")
			if err := os.WriteFile(sentinel, []byte("existing output"), 0o600); err != nil {
				t.Fatal(err)
			}
			for attempt := 0; attempt < 2; attempt++ {
				job, err := m.rebuildQueuedNZBJob(m.ctx, entry)
				if err != nil {
					t.Fatal(err)
				}
				if entry.Name != name || entry.OriginalFilename != original || entry.OutputName != output || entry.DownloadPath() != downloadPath || job.NZBMeta.Name != name || job.Request.Name != name {
					t.Fatalf("rebuild %d changed name/output identity: entry=%+v metadata=%q request=%q", attempt+1, entry, job.NZBMeta.Name, job.Request.Name)
				}
				if _, err := safeUsenetEntryDownloadPath(m.config.DownloadFolder, entry); err != nil {
					t.Fatalf("rebuild %d broke output containment: %v", attempt+1, err)
				}
				if err := m.queue.Update(entry); err != nil {
					t.Fatal(err)
				}
				if attempt == 0 {
					m.cancel()
					m.jobQueue.Close()
					m.jobQueue = nil
					if err := m.usenet.Close(); err != nil {
						t.Fatal(err)
					}
					if err := m.storage.Close(); err != nil {
						t.Fatal(err)
					}
					store, err := storage.NewStorage(filepath.Join(config.GetMainPath(), "db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := store.Close(); err != nil {
							t.Error(err)
						}
					})
					m.storage = store
					restartedUsenet, err := usenet.New()
					if err != nil {
						t.Fatal(err)
					}
					m.usenet = restartedUsenet
					t.Cleanup(func() {
						if err := restartedUsenet.Close(); err != nil {
							t.Error(err)
						}
					})
					m.entryLifecycle = newEntryLifecycle()
					m.queue = newLifecycleTestQueue(store, m.entryLifecycle)
					m.resetLifecycle()
					entry, err = m.queue.GetTorrent(entry.InfoHash)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			after, err := os.Stat(downloadPath)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("recovery replaced the existing output directory", err)
			}
			assertManagerFileContents(t, sentinel, "existing output")
		})
	}
}

func TestQueuedNZBRecoveryRejectsUnsafePlacementBeforeChangingArtifacts(t *testing.T) {
	if nntptest.Isolate(t) {
		return
	}
	for _, scenario := range []string{"different output", "different save root", "unsafe name", "previously shortened name"} {
		t.Run(scenario, func(t *testing.T) {
			m := newNZBRecoveryNameTestManager(t)
			entry := admitRecoveryNameNZB(t, m, "Demo.S01E01.WEB.H264.nzb")
			metadata, err := m.usenet.GetNZBHeader(entry.InfoHash)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := os.ReadFile(entry.Magnet)
			if err != nil {
				t.Fatal(err)
			}
			source, err := os.ReadFile(metadata.Path)
			if err != nil {
				t.Fatal(err)
			}
			downloadPath := entry.DownloadPath()
			sentinel := filepath.Join(downloadPath, "preserve-existing.txt")
			if err := os.WriteFile(sentinel, []byte("existing output"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "different output":
				entry.OutputName = "different-release"
			case "different save root":
				entry.SavePath = t.TempDir()
			case "unsafe name":
				entry.Name = "../outside"
			case "previously shortened name":
				entry.Name = "Demo.S01E01.WEB"
			}
			if _, err := m.rebuildQueuedNZBJob(m.ctx, entry); err == nil {
				t.Fatal("unsafe/stale placement was accepted")
			}
			assertManagerFileContents(t, entry.Magnet, string(staged))
			assertManagerFileContents(t, metadata.Path, string(source))
			assertManagerFileContents(t, sentinel, "existing output")
			current, err := m.usenet.GetNZBHeader(entry.InfoHash)
			if err != nil || current.Name != metadata.Name {
				t.Fatalf("rejected recovery rewrote metadata: %+v %v", current, err)
			}
		})
	}
}

func TestQueuedNZBRecoveryCancellationPreservesSourceAndIdentity(t *testing.T) {
	if nntptest.Isolate(t) {
		return
	}
	m := newNZBRecoveryNameTestManager(t)
	entry := admitRecoveryNameNZB(t, m, "Demo.S01E01.WEB.H264.nzb")
	staged, err := os.ReadFile(entry.Magnet)
	if err != nil {
		t.Fatal(err)
	}
	name, original, output, stagedPath := entry.Name, entry.OriginalFilename, entry.OutputName, entry.Magnet
	ctx, cancel := context.WithCancel(m.ctx)
	cancel()
	if _, err := m.rebuildQueuedNZBJob(ctx, entry); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled recovery was admitted", err)
	}
	if entry.Name != name || entry.OriginalFilename != original || entry.OutputName != output || entry.Magnet != stagedPath {
		t.Fatal("canceled recovery changed persisted identities")
	}
	assertManagerFileContents(t, stagedPath, string(staged))
}

func TestReparseNZBRejectsInvalidCanonicalIdentityWithoutIO(t *testing.T) {
	for _, tc := range []struct{ id, name string }{
		{id: "", name: "valid"},
		{id: "../outside", name: "valid"},
		{id: "33333333-3333-4333-8333-333333333333", name: ""},
		{id: "33333333-3333-4333-8333-333333333333", name: "../outside"},
		{id: "33333333-3333-4333-8333-333333333333", name: "CON"},
	} {
		// An uninitialized client would panic if invalid identity reached any
		// network/storage operation instead of failing before parsing.
		u := &usenet.Usenet{}
		if _, _, err := u.ReparseWithID(context.Background(), tc.id, tc.name, []byte(nntptest.NZB), "tv"); err == nil {
			t.Fatalf("invalid canonical identity accepted: %+v", tc)
		}
	}
}
