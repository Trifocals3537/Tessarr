package arr

import (
	"strings"
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/puzpuzpuz/xsync/v4"
)

func TestSyncFromConfigKeepsHostAndCredentialTogether(t *testing.T) {
	s := &Storage{arrs: xsync.NewMap[string, *Arr]()}
	original := New("tv", "https://old.test", "old-token", false, nil, "", "manual")
	s.AddOrUpdate(original)
	s.AddOrUpdate(New("removed", "https://removed.test", "removed-token", false, nil, "", ""))
	discovered := New("discovered", "https://discovered.test", "other-token", false, nil, "", "auto")
	s.AddOrUpdate(discovered)
	s.SyncFromConfig([]config.Arr{{Name: "tv", Host: "https://sonarr.test", Token: "new-token", SkipRepair: true}})

	if got := s.MatchCredentials("tv", "https://sonarr.test", "new-token"); got == nil || got.Type != Sonarr || !got.SkipRepair {
		t.Fatalf("edited connection did not become active: %+v", got)
	}
	if original.Token != "old-token" || original.Host != "https://old.test" ||
		s.MatchCredentials("tv", original.Host, "new-token") != nil ||
		s.MatchCredentials("tv", "https://sonarr.test", original.Token) != nil {
		t.Fatal("update mixed old and new connection details")
	}
	if s.Get("removed") != nil || s.Get("discovered") != discovered {
		t.Fatal("sync should remove omitted manual connections and retain discovered ones")
	}
	s.SyncFromConfig(nil)
	if s.Get("tv") != nil {
		t.Fatal("last configured connection survived removal")
	}
}

func TestConstantTimeStringEqual(t *testing.T) {
	tests := []struct {
		name        string
		left, right string
		want        bool
	}{
		{name: "equal", left: "token", right: "token", want: true},
		{name: "different", left: "token", right: "other", want: false},
		{name: "different lengths", left: "token", right: "token-extra", want: false},
		{name: "empty", left: "", right: "", want: true},
		{
			name:  "oversized",
			left:  strings.Repeat("a", maxCredentialCompareBytes+1),
			right: strings.Repeat("a", maxCredentialCompareBytes+1),
			want:  false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := constantTimeStringEqual(test.left, test.right); got != test.want {
				t.Fatalf("constantTimeStringEqual() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestMatchCredentialsOnlyReturnsConfiguredArrs(t *testing.T) {
	storage := &Storage{arrs: xsync.NewMap[string, *Arr]()}
	sonarr := New("sonarr", "http://sonarr:8989", "sonarr-token", false, nil, "", "manual")
	radarr := New("radarr", "http://radarr:7878", "radarr-token", false, nil, "", "manual")
	storage.arrs.Store(sonarr.Name, sonarr)
	storage.arrs.Store(radarr.Name, radarr)

	if got := storage.MatchCredentials("sonarr", sonarr.Host, sonarr.Token); got != sonarr {
		t.Fatalf("category match = %#v, want sonarr", got)
	}
	if got := storage.MatchCredentials("", radarr.Host, radarr.Token); got != radarr {
		t.Fatalf("credential search = %#v, want radarr", got)
	}
	if got := storage.MatchCredentials("sonarr", "http://attacker.invalid", "secret"); got != nil {
		t.Fatalf("unconfigured host matched %#v", got)
	}
	if got := storage.MatchCredentials("sonarr", sonarr.Host, "wrong"); got != nil {
		t.Fatalf("wrong token matched %#v", got)
	}
}
