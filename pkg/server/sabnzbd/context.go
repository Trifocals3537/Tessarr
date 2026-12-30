package sabnzbd

import (
	"context"
	"net/http"
	"strings"

	"github.com/Trifocals3537/tessarr/internal/config"
	"github.com/Trifocals3537/tessarr/internal/httpsecurity"
	"github.com/Trifocals3537/tessarr/internal/utils"

	"github.com/Trifocals3537/tessarr/pkg/arr"
)

type contextKey string

const (
	modeKey     contextKey = "mode"
	arrKey      contextKey = "arr"
	categoryKey contextKey = "category"
)

func getMode(ctx context.Context) string {
	if mode, ok := ctx.Value(modeKey).(string); ok {
		return mode
	}
	return ""
}

func (s *SABnzbd) categoryContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !httpsecurity.ProtocolRequestAllowed(r, config.Get().AppURL) {
			http.Error(w, "Cross-site request rejected", http.StatusForbidden)
			return
		}
		contentType := strings.ToLower(r.Header.Get("Content-Type"))
		var err error
		if strings.Contains(contentType, "multipart/form-data") {
			err = utils.ParseMultipartFormBounded(
				w,
				r,
				utils.MaxImportRequestBytes,
				utils.MaxMultipartMemoryBytes,
			)
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			if err == nil &&
				utils.MultipartFormPartCount(r.MultipartForm) > utils.MaxMultipartFormParts {
				s.writeError(w, "Request has too many multipart fields", http.StatusRequestEntityTooLarge)
				return
			}
		} else {
			err = utils.ParseFormBounded(w, r, utils.MaxImportRequestBytes)
		}
		if err != nil {
			if utils.IsRequestTooLarge(err) {
				s.writeError(w, "Request is too large", http.StatusRequestEntityTooLarge)
				return
			}
			s.writeError(w, "Invalid form request", http.StatusBadRequest)
			return
		}

		category := r.FormValue("category")
		if category == "" {
			category = r.FormValue("cat")
		}

		ctx := context.WithValue(r.Context(), categoryKey, strings.TrimSpace(category))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func getArrFromContext(ctx context.Context) *arr.Arr {
	if a, ok := ctx.Value(arrKey).(*arr.Arr); ok {
		return a
	}
	return nil
}

func getCategory(ctx context.Context) string {
	if category, ok := ctx.Value(categoryKey).(string); ok {
		return category
	}
	return ""
}

// modeContext extracts the mode parameter from the request
func (s *SABnzbd) modeContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// categoryContext has already parsed the request through the bounded
		// form helpers, so FormValue can safely support both query parameters
		// and the POST form fields used by SAB-compatible clients.
		mode := r.FormValue("mode")
		category := getCategory(r.Context())

		// Keep the Arr admitted by authContext. Replacing it here used to
		// discard configured provider selection and download policy after
		// authentication had already succeeded.
		a := getArrFromContext(r.Context())
		if a == nil {
			downloadUncached := false
			a = arr.New(category, "", "", false, &downloadUncached, "", "auto")
		}

		ctx := context.WithValue(r.Context(), modeKey, strings.TrimSpace(mode))
		ctx = context.WithValue(ctx, arrKey, a)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// authContext authenticates the bounded form parsed by categoryContext.
// Keep the application token out of Arr credentials and download records.
func (s *SABnzbd) authContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		category := getCategory(ctx)
		username, password := r.FormValue("ma_username"), r.FormValue("ma_password")
		arrs := s.manager.Arr()
		cfg := config.Get()
		keys := r.Form["apikey"]
		var a *arr.Arr
		// Prefer the installation key and resolve routing by category. Clients
		// with a placeholder key can still use their saved Arr or Tessarr login.
		if len(keys) == 1 && !cfg.NeedsAuth() && cfg.VerifyAPIToken(keys[0]) {
			a = arrs.GetOrCreate(category)
		} else if matched := arrs.MatchCredentials(category, username, password); matched != nil {
			a = matched
		} else {
			requireCredentials := cfg.UseAuth || (httpsecurity.GETMutationNeedsCredentials(r) && isGETAction(r))
			if requireCredentials && !config.VerifyAuth(username, password) {
				http.Error(w, "Invalid SABnzbd API Key or credentials", http.StatusUnauthorized)
				return
			}
			a = arrs.GetOrCreate(category)
		}
		ctx = context.WithValue(ctx, arrKey, a)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isGETAction(r *http.Request) bool {
	switch strings.TrimSpace(r.FormValue("mode")) {
	case ModeQueue, ModeHistory:
		return r.FormValue("name") != ""
	case ModeConfig, ModeGetConfig:
		return strings.EqualFold(strings.TrimSpace(r.FormValue("name")), "set_pause")
	case ModeVersion, ModeGetCats, ModeGetScripts, ModeGetFiles, ModeStatus, ModeFullStatus:
		return false
	default:
		// Unknown and future action modes must not silently inherit the
		// unauthenticated read policy.
		return true
	}
}
