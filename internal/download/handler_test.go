package download

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"archded/internal/database"
	"archded/internal/releases"
	"archded/internal/ui/layout"
	"archded/internal/web"
)

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	for _, stmt := range []string{
		`INSERT INTO release (version, available, info, release_date, kernel_version, file_name, file_length, created) VALUES
			('2024.01.01', 1, 'January release', 1704067200, '6.6.7', 'archlinux-2024.01.01-x86_64.iso', 900000000, 1704067200),
			('2023.06.01', 0, 'June release', 1685577600, '6.3.9', 'archlinux-2023.06.01-x86_64.iso', 800000000, 1685577600),
			('0.7.1', 0, 'Legacy release', 1180000000, '', 'archlinux-0.7.1.iso', 0, 1180000000)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	return db
}

func testManifest() *layout.Manifest {
	m, _ := layout.NewManifest([]byte(`{}`))
	return m
}

func newTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	db := setupTestDB(t)
	handler := NewHandler(
		releases.NewRepository(db),
		testManifest(),
		"https://geo.mirror.pkgbuild.com/",
	)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	return mux
}

func TestIndex(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download", nil))

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestISO_Available(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2024.01.01/archlinux-2024.01.01-x86_64.iso", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected 307, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://geo.mirror.pkgbuild.com/") {
		t.Errorf("expected redirect to mirror, got %q", loc)
	}
	if !strings.Contains(loc, "iso/2024.01.01/archlinux-2024.01.01-x86_64.iso") {
		t.Errorf("expected ISO path in redirect, got %q", loc)
	}
}

func TestISO_Unavailable(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2023.06.01/archlinux-2023.06.01-x86_64.iso", nil))

	if rr.Code != http.StatusMovedPermanently {
		t.Errorf("expected 301 to archive, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://archive.archlinux.org/") {
		t.Errorf("expected archive redirect, got %q", loc)
	}
}

func TestISOLookupFailure(t *testing.T) {
	db := setupTestDB(t)
	mux := http.NewServeMux()
	NewHandler(releases.NewRepository(db), testManifest(), "https://example.org/").RegisterRoutes(mux)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/download/iso/2024.01.01", "/download/iso/2024.01.01/archlinux.iso"} {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("%s: expected 500, got %d", path, rr.Code)
		}
	}
}

func TestISO_NotFound(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/9999.99.99/file.iso", nil))

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestISODir_Available(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2024.01.01", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected 307, got %d", rr.Code)
	}
}

func TestISODir_AvailableWithTrailingSlashMiddleware(t *testing.T) {
	handler := web.RedirectTrailingSlash()(newTestMux(t))

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2024.01.01", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want %d; redirects to %q", rr.Code, http.StatusTemporaryRedirect, rr.Header().Get("Location"))
	}
	if loc := rr.Header().Get("Location"); !strings.HasPrefix(loc, "https://geo.mirror.pkgbuild.com/") {
		t.Errorf("Location = %q, want mirror redirect", loc)
	}
}

func TestISODir_Unavailable(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2023.06.01", nil))

	if rr.Code != http.StatusMovedPermanently {
		t.Errorf("expected 301 to archive, got %d", rr.Code)
	}
}

func TestPkg(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/core/os/x86_64/linux-6.6.7-1-x86_64.pkg.tar.zst", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected 307, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.Contains(loc, "core/os/x86_64/linux-6.6.7-1-x86_64.pkg.tar.zst") {
		t.Errorf("expected package path in redirect, got %q", loc)
	}
}

func TestFallback(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/some/path", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected 307, got %d", rr.Code)
	}
}

func TestISO_VersionDirMap(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/0.7.1/archlinux-0.7.1.iso", nil))

	if rr.Code != http.StatusMovedPermanently {
		t.Errorf("expected 301 to archive, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.Contains(loc, "iso/0.7/archlinux-0.7.1.iso") {
		t.Errorf("expected version dir mapping 0.7.1→0.7, got %q", loc)
	}
}

func TestISODir_VersionDirMap(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/0.7.1", nil))

	if rr.Code != http.StatusMovedPermanently {
		t.Errorf("expected 301 to archive, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.Contains(loc, "iso/0.7/") {
		t.Errorf("expected version dir mapping, got %q", loc)
	}
}

func TestISO_SigFile(t *testing.T) {
	mux := newTestMux(t)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/download/iso/2024.01.01/archlinux-2024.01.01-x86_64.iso.sig", nil))

	if rr.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected 307, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.HasSuffix(loc, ".iso.sig") {
		t.Errorf("expected .sig in redirect, got %q", loc)
	}
}
