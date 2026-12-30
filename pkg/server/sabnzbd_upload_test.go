package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/internal/testutil/nntptest"
	"github.com/Trifocals3537/tessarr/pkg/manager"
	"github.com/Trifocals3537/tessarr/pkg/server/sabnzbd"
)

// Exercise the public route, NZB parser, worker and history with no network
// dependency outside this test process. Runs in the normal CI test suite.
func TestSABAPIKeyNZBUpload(t *testing.T) {
	if nntptest.Isolate(t) {
		return
	}
	const key = "test-sab-upload-key"
	cfg := useServerTestConfig(t, "127.0.0.1", true, &config.Auth{
		Username: "operator", Password: "hash", APIToken: key,
	})
	if err := cfg.ApplyAuthCredentials("operator", "fixture-password"); err != nil {
		t.Fatal(err)
	}
	cfg.Auth.APIToken = key
	cfg.DownloadFolder = t.TempDir()
	cfg.Mount.MountPath = t.TempDir()
	cfg.Usenet.DiskBufferPath = t.TempDir()
	cfg.Debrids = nil
	cfg.Categories = []string{"tv"}
	cfg.DefaultDownloadAction = config.DownloadActionDownload
	cfg.Retries = 0
	cfg.Usenet.Providers = []config.UsenetProvider{nntptest.Start(t, nntptest.Responses{ServePayload: true})}
	mgr := manager.New()
	t.Cleanup(func() {
		mgr.Stop()
		logger.Close()
	})
	router := New(mgr).router
	request := func(t *testing.T, r *http.Request, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), key) || strings.Contains(w.Header().Get("Location"), key) {
			t.Fatal("SAB response exposed the API key")
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), result) != nil {
			t.Fatalf("unexpected SAB response (HTTP %d): %s", w.Code, w.Body.String())
		}
	}

	for _, tc := range []struct{ method, deletion string }{
		{"query", ""},
		{"form", "&del_files=0"},
		{"legacy", "&del_files=1"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			endpoint := "/sabnzbd/api?mode=addfile&output=json&cat=tv"
			switch tc.method {
			case "query":
				endpoint += "&apikey=" + key
			case "form":
				if err := form.WriteField("apikey", key); err != nil {
					t.Fatal(err)
				}
			case "legacy":
				endpoint += "&ma_username=operator&ma_password=fixture-password&apikey=unused"
			}
			part, err := form.CreateFormFile("name", tc.method+".nzb")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(nntptest.NZB)); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, endpoint, &body)
			r.Header.Set("Content-Type", form.FormDataContentType())
			var added sabnzbd.AddNZBResponse
			request(t, r, &added)
			if !added.Status || added.Error != "" || len(added.NzoIds) != 1 || added.NzoIds[0] == "" {
				t.Fatal("expected exactly one admitted NZB")
			}
			id := url.QueryEscape(added.NzoIds[0])
			historyURL := "/sabnzbd/api?mode=history&apikey=" + key + "&category=tv&nzo_ids=" + id
			deadline := time.Now().Add(15 * time.Second)
			var history sabnzbd.HistoryResponse
			for {
				request(t, httptest.NewRequest(http.MethodGet, historyURL, nil), &history)
				if len(history.History.Slots) > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("uploaded NZB never reached history")
				}
				time.Sleep(25 * time.Millisecond)
			}
			slot := history.History.Slots[0]
			if len(history.History.Slots) != 1 || slot.NzoId != added.NzoIds[0] || slot.Category != "tv" || slot.Status != "Completed" {
				t.Fatalf("unexpected upload history: %+v", history.History.Slots)
			}
			checkPayload := func() {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(slot.Storage, tc.method+".mkv"))
				if err != nil || string(data) != strings.Repeat("A", 1024) {
					t.Fatalf("expected original article in download folder: %v", err)
				}
			}
			checkPayload()
			removeURL := "/sabnzbd/api?mode=history&name=delete&apikey=" + key + "&value=" + id + tc.deletion
			var removed sabnzbd.StatusResponse
			request(t, httptest.NewRequest(http.MethodGet, removeURL, nil), &removed)
			if !removed.Status {
				t.Fatal("could not retire NZB history")
			}
			if tc.deletion == "&del_files=1" {
				if _, err := os.Lstat(slot.Storage); !os.IsNotExist(err) {
					t.Fatalf("explicit delete left the owned download in place: %v", err)
				}
			} else {
				checkPayload()
			}
		})
	}
}
