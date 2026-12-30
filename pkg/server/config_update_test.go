package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/logger"
	"github.com/Trifocals3537/tessarr/pkg/manager"
)

func representativeConfig() *config.Config {
	return &config.Config{
		BindAddress: "127.0.0.1",
		Port:        "8282",
		LogLevel:    "info",
		Debrids: []config.Debrid{{
			Name:     "primary",
			Provider: "realdebrid",
			APIKey:   "secret",
		}},
		Mount: config.Mount{
			Type:      config.MountTypeDFS,
			MountPath: "/mnt/media",
			DFS: config.DFS{
				ChunkSize: "32MB",
			},
		},
		Usenet: config.Usenet{
			MaxConnections: 12,
			ReadAhead:      "16MB",
		},
		DownloadFolder: "/downloads",
	}
}

func TestDecodeConfigPatchPreservesOmittedSections(t *testing.T) {
	current := representativeConfig()
	updated, err := decodeConfigUpdate(
		http.MethodPatch,
		strings.NewReader(`{"log_level":"debug","mount":{"dfs":{"chunk_size":"64MB"}}}`),
		current,
	)
	if err != nil {
		t.Fatalf("decode PATCH: %v", err)
	}

	if updated.LogLevel != "debug" {
		t.Fatalf("log level = %q, want debug", updated.LogLevel)
	}
	if len(updated.Debrids) != 1 || updated.Debrids[0].APIKey != "secret" {
		t.Fatalf("debrids were not preserved: %#v", updated.Debrids)
	}
	if updated.Mount.Type != config.MountTypeDFS || updated.Mount.MountPath != "/mnt/media" {
		t.Fatalf("mount identity was not preserved: %#v", updated.Mount)
	}
	if updated.Mount.DFS.ChunkSize != "64MB" {
		t.Fatalf("chunk size = %q, want 64MB", updated.Mount.DFS.ChunkSize)
	}
	if updated.Usenet.MaxConnections != 12 {
		t.Fatalf("usenet config was not preserved: %#v", updated.Usenet)
	}
}

func TestDecodeConfigPatchPreservesOmittedNestedUsenetFields(t *testing.T) {
	current := representativeConfig()
	current.Usenet.ConnIdleTimeout = "5m"

	updated, err := decodeConfigUpdate(
		http.MethodPatch,
		strings.NewReader(`{"usenet":{"max_connections":6,"read_ahead":"32MB"}}`),
		current,
	)
	if err != nil {
		t.Fatalf("decode nested Usenet PATCH: %v", err)
	}
	if updated.Usenet.MaxConnections != 6 || updated.Usenet.ReadAhead != "32MB" {
		t.Fatalf("updated Usenet fields were not applied: %#v", updated.Usenet)
	}
	if updated.Usenet.ConnIdleTimeout != "5m" {
		t.Fatalf("connection idle timeout = %q, want preserved 5m", updated.Usenet.ConnIdleTimeout)
	}
}

func TestDecodeConfigPatchNullRemovesField(t *testing.T) {
	current := representativeConfig()
	current.AppURL = "https://example.test"

	updated, err := decodeConfigUpdate(
		http.MethodPatch,
		strings.NewReader(`{"app_url":null}`),
		current,
	)
	if err != nil {
		t.Fatalf("decode PATCH: %v", err)
	}
	if updated.AppURL != "" {
		t.Fatalf("app URL = %q, want empty after null merge patch", updated.AppURL)
	}
}

func TestDecodeLegacyPostRejectsPartialDocument(t *testing.T) {
	_, err := decodeConfigUpdate(
		http.MethodPost,
		strings.NewReader(`{"log_level":"debug"}`),
		representativeConfig(),
	)
	if err == nil {
		t.Fatal("partial legacy POST succeeded")
	}
	for _, field := range legacyPostRequiredFields {
		if !strings.Contains(err.Error(), field) {
			t.Fatalf("error %q does not identify missing field %q", err, field)
		}
	}
}

func TestDecodeLegacyPostAcceptsCompleteDocument(t *testing.T) {
	updated, err := decodeConfigUpdate(
		http.MethodPost,
		strings.NewReader(`{
			"log_level":"debug",
			"debrids":[],
			"mount":{"type":"none"},
			"usenet":{"providers":[]}
		}`),
		representativeConfig(),
	)
	if err != nil {
		t.Fatalf("decode complete legacy POST: %v", err)
	}
	if updated.LogLevel != "debug" {
		t.Fatalf("log level = %q, want debug", updated.LogLevel)
	}
	if updated.Debrids == nil {
		t.Fatal("explicit empty debrids array was not retained")
	}
	if updated.BindAddress != "127.0.0.1" {
		t.Fatalf("legacy POST erased an omitted field: bind address = %q", updated.BindAddress)
	}
}

func TestDecodeConfigPutReplacesOmittedSections(t *testing.T) {
	updated, err := decodeConfigUpdate(
		http.MethodPut,
		strings.NewReader(`{"log_level":"debug"}`),
		representativeConfig(),
	)
	if err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if len(updated.Debrids) != 0 || updated.Mount.Type != "" {
		t.Fatalf("PUT did not replace the document: %#v", updated)
	}
}

func TestDecodeConfigUpdateRejectsNonObjectAndOversizedBodies(t *testing.T) {
	if _, err := decodeConfigUpdate(http.MethodPatch, strings.NewReader(`[]`), representativeConfig()); err == nil {
		t.Fatal("array PATCH succeeded")
	}

	oversized := strings.NewReader(strings.Repeat(" ", maxConfigRequestBytes+1))
	if _, err := decodeConfigUpdate(http.MethodPatch, oversized, representativeConfig()); err == nil {
		t.Fatal("oversized PATCH succeeded")
	}
}

func TestConfigPreviewAndLiveGuard(t *testing.T) {
	previous := config.GetMainPath()
	dir := t.TempDir()
	config.Reset()
	t.Cleanup(func() {
		config.Reset()
		config.SetConfigPath(previous)
	})
	if err := config.SetConfigPath(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	initial := `{"bind_address":"127.0.0.1","port":"8282","log_level":"info","mount":{"type":"none"},
		"debrids":[{"name":"primary","provider":"realdebrid","api_key":"example"}],"download_folder":"/downloads"}`
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	active := config.Get()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	for _, tc := range []struct {
		name    string
		body    string
		status  int
		restart bool
	}{
		{"log level", `{"log_level":"debug"}`, 200, false},
		{"inactive mount", `{"mount":{"dfs":{"chunk_size":"64MB"}}}`, 200, false},
		{"mixed", `{"port":"8283","log_level":"debug"}`, 200, true},
		{"preserve secret", `{"debrids":[{"name":"primary","provider":"realdebrid","api_key":"__TESSARR_REDACTED__"}]}`, 200, false},
		{"incomplete", `{"debrids":[]}`, 400, false},
		{"bad Arr host", `{"arrs":[{"name":"tv","host":"bad","token":"key"}]}`, 400, false},
		{"valid schedules", `{"repair":{"enabled":true,"schedule":"0 4 * * *","stop_schedule":"09:00","recheck_interval":"2d"}}`, 200, false},
		{"bad schedule", `{"repair":{"enabled":true,"schedule":"bogus"}}`, 400, false},
		{"zero schedule", `{"repair":{"enabled":true,"schedule":"0s"}}`, 400, false},
		{"bad stop", `{"repair":{"enabled":true,"schedule":"1h","stop_schedule":"25:00"}}`, 400, false},
		{"bad interval", `{"repair":{"enabled":true,"schedule":"1h","recheck_interval":"-5m"}}`, 400, false},
		{"bad patch", `[]`, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			s.handlePreviewConfig(res, httptest.NewRequest(http.MethodPatch, "/api/config/preview", strings.NewReader(tc.body)))
			if res.Code != tc.status || strings.Contains(res.Body.String(), "example") {
				t.Fatalf("unexpected preview: %d %s", res.Code, res.Body)
			}
			if res.Code == 200 {
				var got map[string]bool
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got) != 1 || got["restart_required"] != tc.restart {
					t.Fatalf("preview: %s, err: %v", res.Body, err)
				}
			} else {
				save := httptest.NewRecorder()
				s.handleUpdateConfig(save, httptest.NewRequest(http.MethodPatch, "/api/config", strings.NewReader(tc.body)))
				if save.Code != http.StatusBadRequest || config.Get() != active {
					t.Fatalf("invalid preview was accepted on save: %d %s", save.Code, save.Body)
				}
			}
		})
	}
	res := httptest.NewRecorder()
	s.handleUpdateConfig(res, httptest.NewRequest(http.MethodPatch, "/api/config?restart=deny", strings.NewReader(`{"port":"8383"}`)))
	if res.Code != http.StatusConflict || s.restartPending || config.Get() != active {
		t.Fatalf("unexpected live-only result: %d, pending: %v", res.Code, s.restartPending)
	}
	if after, err := os.ReadFile(path); err != nil || string(before) != string(after) {
		t.Fatalf("configuration changed on disk, err: %v", err)
	}
}

func TestLiveConfigPreservesRepairScheduleOnUnrelatedChange(t *testing.T) {
	cfg := useServerTestConfig(t, "127.0.0.1", false, &config.Auth{})
	cfg.DownloadFolder = t.TempDir()
	cfg.Mount.Type = "none"
	cfg.Usenet.Providers = []config.UsenetProvider{{Host: "news.example.test", Port: 563, Username: "test", Password: "example", MaxConnections: 2}}
	if err := cfg.ValidateNormalized(); err != nil {
		t.Fatal(err)
	}
	m := manager.New()
	t.Cleanup(func() { m.Stop(); logger.Close() })
	s := &Server{manager: m}
	patch := func(body string) {
		t.Helper()
		res := httptest.NewRecorder()
		s.handleUpdateConfig(res, httptest.NewRequest(http.MethodPatch, "/api/config?restart=deny", strings.NewReader(body)))
		if res.Code != http.StatusOK {
			t.Fatalf("live save: %d %s", res.Code, res.Body)
		}
	}
	patch(`{"repair":{"enabled":true,"schedule":"12h","arrs":["tv"]}}`)
	jobs := m.Scheduler().Jobs()
	if len(jobs) != 1 {
		t.Fatalf("expected one Repair job, got %d", len(jobs))
	}
	patch(`{"log_level":"debug"}`)
	if after := m.Scheduler().Jobs(); len(after) != 1 || after[0].ID() != jobs[0].ID() {
		t.Fatal("log level edit restarted Repair")
	}
	rejected := httptest.NewRecorder()
	s.handleUpdateRepairConfig(rejected, httptest.NewRequest(http.MethodPut, "/api/repair/config",
		strings.NewReader(`{"enabled":true,"schedule":"12h","stop_schedule":"bogus"}`)))
	if rejected.Code != http.StatusBadRequest || config.Get().Repair.StopSchedule != "" {
		t.Fatal("invalid stop schedule accepted through the Repair endpoint")
	}
	patch(`{"repair":{"enabled":false}}`)
	if len(m.Scheduler().Jobs()) != 0 {
		t.Fatal("disabling Repair did not remove its schedule")
	}
}

func TestHandleUpdateConfigRejectsWhileRestartPending(t *testing.T) {
	s := &Server{restartPending: true}
	request := httptest.NewRequest(http.MethodPatch, "/api/config", strings.NewReader(`{"log_level":"debug"}`))
	response := httptest.NewRecorder()

	s.handleUpdateConfig(response, request)

	if response.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusConflict)
	}
	if response.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", response.Header().Get("Retry-After"))
	}
}

func TestValidateConfigUpdateFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*config.Config)
		wantErr bool
	}{
		{
			name: "private subnet with authentication and WebDAV disabled",
			mutate: func(cfg *config.Config) {
				cfg.BindAddress = "192.0.2.10"
				cfg.UseAuth = true
				cfg.DisableWebDav = true
				cfg.AllowedClientCIDRs = []string{"192.0.2.10/32"}
			},
		},
		{
			name: "private subnet without authentication",
			mutate: func(cfg *config.Config) {
				cfg.BindAddress = "192.0.2.10"
				cfg.DisableWebDav = true
			},
			wantErr: true,
		},
		{
			name: "private subnet with unprotected WebDAV",
			mutate: func(cfg *config.Config) {
				cfg.BindAddress = "192.0.2.10"
				cfg.UseAuth = true
			},
			wantErr: true,
		},
		{
			name: "invalid client network",
			mutate: func(cfg *config.Config) {
				cfg.AllowedClientCIDRs = []string{"not-a-network"}
			},
			wantErr: true,
		},
		{
			name: "missing providers",
			mutate: func(cfg *config.Config) {
				cfg.Debrids = nil
				cfg.Usenet = config.Usenet{}
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := representativeConfig()
			test.mutate(cfg)
			err := validateConfigUpdate(cfg)
			if (err != nil) != test.wantErr {
				t.Fatalf(
					"validateConfigUpdate() error = %v, wantErr %t",
					err,
					test.wantErr,
				)
			}
		})
	}
}

func TestHandleUpdateConfigRejectsInvalidPolicyBeforePersistence(t *testing.T) {
	previousPath := config.GetMainPath()
	configDir := t.TempDir()
	config.Reset()
	config.SetConfigPath(configDir)
	t.Cleanup(func() {
		config.Reset()
		config.SetConfigPath(previousPath)
	})

	configPath := filepath.Join(configDir, "config.json")
	original := []byte(`{
		"bind_address":"192.0.2.10",
		"port":"8282",
		"use_auth":true,
		"disable_webdav":true,
		"allowed_client_cidrs":["192.0.2.10/32"],
		"debrids":[{"name":"primary","provider":"realdebrid","api_key":"secret"}],
		"download_folder":"/downloads"
	}`)
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	s := &Server{}
	request := httptest.NewRequest(
		http.MethodPatch,
		"/api/config",
		strings.NewReader(`{"allowed_client_cidrs":["not-a-network"]}`),
	)
	response := httptest.NewRecorder()

	s.handleUpdateConfig(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf(
			"status = %d, want %d; body = %q",
			response.Code,
			http.StatusBadRequest,
			response.Body.String(),
		)
	}
	persisted, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Contains(string(persisted), "not-a-network") {
		t.Fatalf("invalid network policy was persisted: %s", persisted)
	}
}
