package feeds

import (
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"net/http"
	"time"

	"archded/internal/news"
	"archded/internal/packages"
	"archded/internal/releases"
	"archded/internal/ui/layout"
)

const (
	feedItems         = 25
	atomContentType   = "application/atom+xml"
	feedMaxAge        = 5 * time.Minute
	releaseFeedMaxAge = 24 * time.Hour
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
	mux.HandleFunc("GET /news/feed", h.newsFeed)
	mux.HandleFunc("GET /packages/feed", h.packagesFeed)
	mux.HandleFunc("GET /releases/feed", h.releasesFeed)
	mux.HandleFunc("GET /planet/atom.xml", h.planetAtomFeed)
	mux.HandleFunc("GET /planet/rss.xml", h.planetRSSFeed)
	mux.HandleFunc("GET /planet", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/news", http.StatusMovedPermanently)
	})
}

type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	XMLNS   string      `xml:"xmlns,attr"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Icon    string      `xml:"icon"`
	Logo    string      `xml:"logo"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomEntry struct {
	ID      string       `xml:"id"`
	Title   string       `xml:"title"`
	Updated string       `xml:"updated"`
	Link    atomLink     `xml:"link"`
	Author  *atomAuthor  `xml:"author,omitempty"`
	Summary string       `xml:"summary,omitempty"`
	Content *atomContent `xml:"content,omitempty"`
}

type atomAuthor struct {
	Name  string `xml:"name"`
	URI   string `xml:"uri,omitempty"`
	Email string `xml:"email,omitempty"`
}

type atomContent struct {
	Type    string `xml:"type,attr,omitempty"`
	Src     string `xml:"src,attr,omitempty"`
	Content string `xml:",chardata"`
}

func writeFeed(w http.ResponseWriter, r *http.Request, feed any, contentType string, maxAge time.Duration) {
	var body bytes.Buffer
	body.WriteString(xml.Header)
	enc := xml.NewEncoder(&body)
	enc.Indent("", "  ")
	if err := enc.Encode(feed); err != nil {
		layout.ServerError(w, "encode feed", err)
		return
	}

	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(maxAge.Seconds())))
	w.Header().Set("Content-Type", contentType+"; charset=UTF-8")
	w.Header().Set("ETag", fmt.Sprintf(`W/"%x"`, sha256.Sum256(body.Bytes())))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body.Bytes()))
}

func formatTime(unix int64) string {
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}
