package sabnzbd

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/utils"
	"github.com/Trifocals3537/tessarr/pkg/arr"
	"github.com/Trifocals3537/tessarr/pkg/storage"
)

const sabTestKey = "fixture-installation-token"

func TestSABAPIKeyRotation(t *testing.T) {
	_, router := newSABRouteTestServer(t)
	check := func(key string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api?mode=version&apikey="+key, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status = %d, want %d", w.Code, want)
		}
	}
	cfg := config.Get()
	cfg.UseAuth = true
	cfg.Auth = nil
	check(sabTestKey, http.StatusUnauthorized)
	cfg.Auth = &config.Auth{APIToken: sabTestKey}
	check(sabTestKey, http.StatusUnauthorized)
	cfg.Auth = &config.Auth{Username: "operator", Password: "hash"}
	check("", http.StatusUnauthorized)
	for _, key := range []string{sabTestKey, "rotated-key"} {
		if _, err := config.Update(func(draft *config.Config) error {
			draft.UseAuth = true
			draft.Auth.APIToken = key
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		check(key, http.StatusOK)
	}
	check(sabTestKey, http.StatusUnauthorized)
}

func TestSABAPIKeyRequests(t *testing.T) {
	_, router := newSABRouteTestServer(t)
	cfg := config.Get()
	cfg.UseAuth = true
	cfg.Auth = &config.Auth{Username: "operator", Password: "hash", APIToken: sabTestKey}

	check := func(t *testing.T, r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), sabTestKey) || strings.Contains(w.Header().Get("Location"), sabTestKey) {
			t.Fatal("response exposed the installation token")
		}
		if w.Code != want {
			t.Fatalf("status = %d, want %d", w.Code, want)
		}
	}
	get := func(query string) *http.Request {
		return httptest.NewRequest(http.MethodGet, "/api?output=json&"+query, nil)
	}

	// HolyArrs probes version and queue without a category before looking up
	// categories, completed paths and jobs.
	for _, query := range []string{
		"mode=version", "mode=queue&limit=1", "mode=get_cats", "mode=fullstatus",
		"mode=get_config&section=categories", "mode=queue&category=tv", "mode=history&nzo_ids=missing",
	} {
		t.Run(query, func(t *testing.T) {
			check(t, get(query+"&apikey="+sabTestKey), http.StatusOK)
		})
	}
	check(t, newSABFormRequest(url.Values{"mode": {ModeVersion}, "apikey": {sabTestKey}}), http.StatusOK)
	for _, suffix := range []string{"", "&apikey=", "&apikey=wrong", "&apikey=arr-token", "&apikey=" + sabTestKey + "&apikey=wrong"} {
		check(t, get("mode=version"+suffix), http.StatusUnauthorized)
	}
	crossSite := get("mode=queue&apikey=" + sabTestKey)
	crossSite.Header.Set("Origin", "https://untrusted.test")
	check(t, crossSite, http.StatusForbidden)

	// The client falls back from GET addurl to a multipart POST with the
	// credential in the URL. Only valid credentials may reach admission.
	check(t, get("mode=addurl&cat=tv&apikey="+sabTestKey), http.StatusMethodNotAllowed)
	invalid := newSABMultipartControlRequest(t, nil)
	invalid.URL.RawQuery = "mode=addfile&cat=tv&apikey=wrong"
	check(t, invalid, http.StatusUnauthorized)
	ambiguous := newSABMultipartControlRequest(t, url.Values{"apikey": {"wrong"}})
	ambiguous.URL.RawQuery = "mode=addfile&cat=tv&apikey=" + sabTestKey
	check(t, ambiguous, http.StatusUnauthorized)
}

func TestSABAPIKeyKeepsArrPolicyAndCredentialsSeparate(t *testing.T) {
	sab, _ := newSABRouteTestServer(t)
	cfg := config.Get()
	if err := cfg.ApplyAuthCredentials("operator", "fixture-password"); err != nil {
		t.Fatal(err)
	}
	cfg.Auth.APIToken = sabTestKey
	sab.manager.Arr().AddOrUpdate(arr.New("movies", "https://radarr.example.test", "movie-token", false, nil, "", "config"))
	for _, tc := range []struct {
		name, category, key, username, password, want string
	}{
		{"configured category", "tv", sabTestKey, "", "", "tv"},
		{"key takes precedence over saved credentials", "movies", sabTestKey, "https://sonarr.example.test", "arr-token", "movies"},
		{"manual category", "remote", sabTestKey, "", "", "remote"},
		{"Sonarr with placeholder key", "tv", "unused", "https://sonarr.example.test", "arr-token", "tv"},
		{"Radarr without category", "", "", "https://radarr.example.test", "movie-token", "movies"},
		{"Tessarr login", "tv", "unused", "operator", "fixture-password", "tv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := url.Values{"mode": {ModeQueue}, "cat": {tc.category}, "apikey": {tc.key},
				"ma_username": {tc.username}, "ma_password": {tc.password}}
			handler := sab.categoryContext(sab.authContext(sab.modeContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := getArrFromContext(r.Context())
				if got == nil || got.Name != tc.want {
					t.Fatal("incorrect Arr selected")
				}
				if configured := sab.manager.Arr().Get(tc.want); configured != nil {
					if got != configured {
						t.Fatal("configured Arr policy was replaced")
					}
				} else if got.Host != "" || got.Token != "" {
					t.Fatal("manual Arr inherited client credentials")
				}
				w.WriteHeader(http.StatusNoContent)
			}))))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, newSABFormRequest(fields))
			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d", w.Code)
			}
		})
	}
}

func TestSABAPIKeyRemoval(t *testing.T) {
	sab, router := newSABRouteTestServer(t)
	cfg := config.Get()
	cfg.UseAuth = true
	cfg.Auth = &config.Auth{Username: "operator", Password: "hash", APIToken: sabTestKey}
	q := sab.manager.Queue()
	for _, entry := range []*storage.Entry{
		{InfoHash: "keep", Category: "tv", Protocol: config.ProtocolNZB, State: storage.EntryStatePausedUP},
		{InfoHash: "failure", Category: "tv", Protocol: config.ProtocolNZB, State: storage.EntryStateError},
		{InfoHash: "batch", Category: "tv", Protocol: config.ProtocolNZB, State: storage.EntryStateDownloading},
		{InfoHash: "default", Category: "tv", Protocol: config.ProtocolNZB, State: storage.EntryStateDownloading},
		{InfoHash: "other", Category: "movies", Protocol: config.ProtocolNZB, State: storage.EntryStateError},
		{InfoHash: "torrent", Category: "tv", Protocol: config.ProtocolTorrent, State: storage.EntryStateError},
	} {
		entry.SavePath = filepath.Join(cfg.DownloadFolder, entry.Category)
		entry.Name = entry.InfoHash
		if err := os.MkdirAll(entry.DownloadPath(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(entry.DownloadPath(), "media"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := q.Add(entry); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(mode, id, params string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api?name=delete&mode="+mode+"&value="+id+"&"+params, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s delete %s status = %d, want %d", mode, id, w.Code, want)
		}
	}
	const key = "apikey=" + sabTestKey
	remove("queue", "keep", "apikey=wrong", http.StatusUnauthorized)
	remove("queue", "keep", key+"&del_files=1&del_files=0", http.StatusBadRequest)
	remove("queue", "keep", key+"&del_files=invalid", http.StatusBadRequest)
	remove("queue", "keep", key+"&del_files=true", http.StatusBadRequest)
	remove("history", "failed", key+"&del_files=1", http.StatusBadRequest)
	remove("history", "keep,other", key+"&del_files=1", http.StatusBadRequest)
	remove("history", "keep,other", key+"&category=tv&del_files=1", http.StatusConflict)
	remove("queue", "keep,torrent", key+"&cat=tv&del_files=1", http.StatusConflict)
	remove("queue", "keep", key+"&cat=tv&category=movies", http.StatusBadRequest)
	remove("queue", "keep", key+"&cat=movies&category=%20", http.StatusBadRequest)
	remove("queue", "keep", key+"&category=tv&category=movies", http.StatusBadRequest)
	remove("queue", "keep", key+"&value=other&cat=tv", http.StatusBadRequest)
	remove("queue", "keep,failed", key+"&cat=tv", http.StatusBadRequest)
	remove("queue", "keep,ALL", key+"&cat=tv", http.StatusBadRequest)
	remove("queue", "keep,"+strings.Repeat("x", int(utils.MaxControlRequestBytes)), key+"&cat=tv", http.StatusRequestEntityTooLarge)
	remove("queue", "keep,", key+"&cat=tv", http.StatusBadRequest)
	remove("queue", "keep,other", "ma_username=https://sonarr.example.test&ma_password=arr-token", http.StatusBadRequest)
	remove("history", "failed", "ma_username=https://sonarr.example.test&ma_password=arr-token", http.StatusBadRequest)
	remove("history", "other", key+"&cat=tv&del_files=1", http.StatusConflict)
	remove("queue", "torrent", key+"&del_files=1", http.StatusConflict)
	r := newSABFormRequest(url.Values{"mode": {"queue"}, "name": {"delete"}, "value": {"keep"}, "cat": {"tv"}})
	r.URL.RawQuery = key + "&category=movies"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("conflicting form and query categories: HTTP %d", w.Code)
	}
	for _, id := range []string{"keep", "failure", "other", "torrent"} {
		if _, err := q.GetTorrent(id); err != nil {
			t.Fatalf("rejected request affected %s: %v", id, err)
		}
	}

	// HolyArrs sends both requests for one ID without a category.
	remove("queue", "keep", key+"&del_files=0", http.StatusOK)
	remove("history", "keep", key+"&del_files=0&archive=0", http.StatusOK)
	remove("queue", "default", key, http.StatusOK)
	remove("history", "default", key+"&del_files=1", http.StatusOK)
	remove("queue", "missing,batch", key+"&cat=tv&category=tv", http.StatusOK)
	remove("history", "failed", key+"&cat=tv&del_files=0", http.StatusOK)
	for _, id := range []string{"keep", "failure", "default", "batch"} {
		if _, err := q.GetTorrent(id); !storage.IsQueuedEntryNotFound(err) {
			t.Fatalf("%s was not retired: %v", id, err)
		}
		data, err := os.ReadFile(filepath.Join(cfg.DownloadFolder, "tv", id, "media"))
		if err != nil || string(data) != "original" {
			t.Fatalf("keep-files removal changed %s: %v", id, err)
		}
	}
	for _, id := range []string{"other", "torrent"} {
		if _, err := q.GetTorrent(id); err != nil {
			t.Fatalf("failed-job cleanup affected %s: %v", id, err)
		}
	}
}
