package server

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

func TestAppNavigation(t *testing.T) {
	templates := template.Must(template.ParseFS(content, "templates/*.html"))
	for page, route := range map[string]string{
		"index": "", "browse": "browse", "repair": "repair", "stats": "stats",
		"config": "settings", "download": "download", "login": "login", "register": "register",
	} {
		t.Run(page, func(t *testing.T) {
			var out bytes.Buffer
			err := templates.ExecuteTemplate(&out, "layout", map[string]any{
				"URLBase": "/gateway/", "Page": page, "Title": "Example",
			})
			if err != nil {
				t.Fatal(err)
			}
			html := out.String()
			if !strings.Contains(html, `src="/gateway/assets/js/common.js"`) ||
				strings.Count(html, `id="themeToggle"`) != 1 {
				t.Fatal("expected shared utilities with the configured URL base")
			}
			if page == "login" || page == "register" {
				if strings.Contains(html, `class="app-nav"`) || strings.Contains(html, `href="/gateway/debug/logs"`) {
					t.Fatal("private navigation on an authentication page")
				}
				return
			}
			for _, href := range []string{"", "browse", "repair", "stats", "settings", "debug/logs"} {
				if !strings.Contains(html, `href="/gateway/`+href+`"`) {
					t.Errorf("missing prefixed link to %q", href)
				}
			}
			if page != "download" {
				if !strings.Contains(html, `href="/gateway/`+route+`" aria-current="page"`) ||
					strings.Count(html, `aria-current="page"`) != 1 {
					t.Error("expected exactly one current page")
				}
				if !strings.Contains(html, `href="/gateway/download"`) {
					t.Error("missing add download link")
				}
			}
			if page == "stats" && strings.Count(html, `id="refresh-stats"`) != 1 {
				t.Error("expected a single activity refresh control")
			}
		})
	}
}
