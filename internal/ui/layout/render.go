package layout

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"syscall"

	"github.com/a-h/templ"
)

func IsClientDisconnect(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET)
}

func Render(w http.ResponseWriter, r *http.Request, page Page, content templ.Component) {
	if !page.NoIndex {
		canonicalPath := page.CanonicalPath
		if canonicalPath == "" {
			canonicalPath = page.Path
		}

		page.CanonicalURL = GetBaseURL(r) + canonicalPath
	}

	for _, file := range page.Manifest.CSS {
		w.Header().Add("Link", "<"+file+">; rel=preload; as=style")
	}

	if err := Base(page, content).Render(r.Context(), w); err != nil {
		if !IsClientDisconnect(err) {
			slog.Error("failed to render page", "error", err)
		}
	}
}

func ServerError(w http.ResponseWriter, msg string, err error) {
	if IsClientDisconnect(err) {
		return
	}
	slog.Error(msg, "error", err)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
