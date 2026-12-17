package sitemap

import (
	"encoding/xml"
	"log/slog"
	"net/http"
	"time"

	"archded/internal/news"
	"archded/internal/packages"
	"archded/internal/releases"
	"archded/internal/ui/layout"
)

type Handler struct {
	news     *news.Repository
	packages *packages.Repository
	releases *releases.Repository
}

func NewHandler(n *news.Repository, p *packages.Repository, r *releases.Repository) *Handler {
	return &Handler{news: n, packages: p, releases: r}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /sitemap.xml", h.index)
}

type urlSet struct {
	XMLName xml.Name  `xml:"urlset"`
	XMLNS   string    `xml:"xmlns,attr"`
	URLs    []siteURL `xml:"url"`
}

type siteURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	baseURL := layout.GetBaseURL(r)

	urls := []siteURL{
		{Loc: baseURL + "/"},
		{Loc: baseURL + "/aur"},
		{Loc: baseURL + "/packages"},
		{Loc: baseURL + "/news"},
		{Loc: baseURL + "/mirrors"},
		{Loc: baseURL + "/releases"},
		{Loc: baseURL + "/download"},
	}

	pkgRefs, err := h.packages.AllStableRefs(ctx)
	if err != nil {
		layout.ServerError(w, "list sitemap packages", err)
		return
	}
	for _, ref := range pkgRefs {
		u := siteURL{Loc: baseURL + "/packages/" + ref.Repository + "/" + ref.Architecture + "/" + ref.Name}
		if ref.BuildDate > 0 {
			u.LastMod = time.Unix(ref.BuildDate, 0).UTC().Format("2006-01-02")
		}
		urls = append(urls, u)
	}

	newsRefs, err := h.news.AllRefs(ctx)
	if err != nil {
		layout.ServerError(w, "list sitemap news", err)
		return
	}
	for _, ref := range newsRefs {
		u := siteURL{Loc: baseURL + ref.URL()}
		if ref.LastModified > 0 {
			u.LastMod = time.Unix(ref.LastModified, 0).UTC().Format("2006-01-02")
		}
		urls = append(urls, u)
	}

	relRefs, err := h.releases.AllRefs(ctx)
	if err != nil {
		layout.ServerError(w, "list sitemap releases", err)
		return
	}
	for _, ref := range relRefs {
		u := siteURL{Loc: baseURL + "/releases/" + ref.Version}
		if ref.Created > 0 {
			u.LastMod = time.Unix(ref.Created, 0).UTC().Format("2006-01-02")
		}
		urls = append(urls, u)
	}

	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Type", "application/xml; charset=UTF-8")
	_, _ = w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(urlSet{
		XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urls,
	}); err != nil && !layout.IsClientDisconnect(err) {
		slog.Error("encode sitemap", "error", err)
	}
}
