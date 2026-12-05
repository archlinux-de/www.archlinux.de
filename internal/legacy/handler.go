package legacy

import (
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

const (
	pkgstatsURL = "https://pkgstats.archlinux.de/"
)

func emptyJSONArray(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("[]"))
}

func RegisterRoutes(mux *http.ServeMux) {
}

type legacyRoute struct {
	pattern *regexp.Regexp
	target  string
}

var legacyRoutes = []legacyRoute{
	{regexp.MustCompile(`^/img/(archicon|archlogo)(?:\.[a-f0-9]+)?\.svg$`), "/static/{1}.svg"},
	{regexp.MustCompile(`^/packages/community-testing/(.+)$`), "/packages/extra-testing/{1}"},
	{regexp.MustCompile(`^/packages/community/(.+)$`), "/packages/extra/{1}"},
	{regexp.MustCompile(`^/download/community-testing/(.+)$`), "/download/extra-testing/{1}"},
	{regexp.MustCompile(`^/download/community/(.+)$`), "/download/extra/{1}"},
	{regexp.MustCompile(`^/style/favicon\.ico$`), "/favicon.ico"},
	{regexp.MustCompile(`^/statistics$`), pkgstatsURL},
	{regexp.MustCompile(`^/statistics/(.+)$`), pkgstatsURL + "{1}"},
	{regexp.MustCompile(`^/js/`), ""},
	{regexp.MustCompile(`^/css/`), ""},
	{regexp.MustCompile(`^/workbox-[a-f0-9]+\.js$`), ""},
	{regexp.MustCompile(`^/img/`), ""},
	{regexp.MustCompile(`^/api/`), ""},
}

func LegacyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, route := range legacyRoutes {
			matches := route.pattern.FindStringSubmatch(r.URL.Path)
			if matches == nil {
				continue
			}

			w.Header().Set("Cache-Control", "public, max-age=86400")

			if route.target == "" {
				w.WriteHeader(http.StatusGone)
				return
			}

			target := route.target
			for i := 1; i < len(matches); i++ {
				target = strings.ReplaceAll(target, "{"+string(rune('0'+i))+"}", matches[i])
			}

			// #nosec G710 -- target is from predefined legacyRoutes
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// HandleLegacyQuery handles legacy ?page= query strings on the root path.
// Returns true if the request was handled.
func HandleLegacyQuery(w http.ResponseWriter, r *http.Request) bool {
	rawQuery := r.URL.RawQuery
	if rawQuery == "" {
		return false
	}

	// Legacy uses ; as separator
	rawQuery = strings.ReplaceAll(rawQuery, ";", "&")
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return false
	}

	page := legacyPage(values)
	if page == "" {
		return false
	}

	if page == "PackagesSuggest" {
		emptyJSONArray(w, r)
		return true
	}

	target := resolveTarget(page, values)
	if target == "" {
		http.NotFound(w, r)
		return true
	}

	// #nosec G710 -- target is from resolveTarget which uses internal/external maps
	http.Redirect(w, r, target, http.StatusMovedPermanently)
	return true
}

// Some historical links encoded the semicolon-separated parameters inside page.
func legacyPage(values url.Values) string {
	page := values.Get("page")
	name, params, packed := strings.Cut(page, ";")
	if !packed {
		return page
	}
	switch name {
	case "PackageDetails", "GetFileFromMirror", "Packages", "MirrorStatus":
		for field := range strings.SplitSeq(params, ";") {
			if key, value, ok := strings.Cut(field, "="); ok {
				values.Add(key, value)
			}
		}
		return name
	default:
		return page
	}
}

var externalRedirects = map[string]string{
	"ArchitectureDifferences": "https://www.archlinux.org/packages/differences/",
	"MirrorProblems":          "https://www.archlinux.org/mirrors/status/#outofsync",
	"MirrorStatusJSON":        "https://www.archlinux.org/mirrors/status/json/",
	"FunStatistics":           pkgstatsURL + "fun",
	"ModuleStatistics":        pkgstatsURL + "module",
	"PackageStatistics":       pkgstatsURL + "package",
	"Statistics":              pkgstatsURL,
	"UserStatistics":          pkgstatsURL,
}

//nolint:goconst // literals are clearer for routes
var internalRedirects = map[string]string{
	"GetRecentNews":     "/news/feed",
	"GetRecentPackages": "/packages/feed",
	"GetOpenSearch":     "/packages/opensearch",
	"MirrorStatus":      "/mirrors",
	"Packages":          "/packages",
	"Start":             "/",
}

func resolveTarget(page string, values url.Values) string {
	if target, ok := externalRedirects[page]; ok {
		return target
	}

	if target, ok := internalRedirects[page]; ok {
		return target
	}

	switch page {
	case "GetFileFromMirror":
		file := values.Get("file")
		clean := path.Clean(file)
		if clean != "" && clean == file && !strings.HasPrefix(clean, "/") && !strings.HasPrefix(clean, "..") {
			return "/download/" + file
		}
		//nolint:goconst // literal is clearer
		return "/download"

	case "PackageDetails":
		repo := values.Get("repo")
		arch := values.Get("arch")
		pkgname := values.Get("pkgname")
		if repo != "" && arch != "" && pkgname != "" {
			return "/packages/" + repo + "/" + arch + "/" + pkgname
		}
		return "/packages"

	}

	return ""
}
