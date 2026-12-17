package packages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"archded/internal/database"
	"archded/internal/pacmandb"
)

func setupSyncDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Exec(`INSERT INTO repository (id, name, architecture) VALUES (1, 'core', 'x86_64')`); err != nil {
		t.Fatal(err)
	}
	return db
}

var coreRepo = repoConfig{Name: "core", Architecture: "x86_64"}

// packagesToArchive creates a gzip-compressed tar archive from package structs,
// matching the pacman .files database format for use in tests.
func packagesToArchive(t *testing.T, packages []pacmandb.Package) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, pkg := range packages {
		dir := fmt.Sprintf("%s-%s", pkg.Name, pkg.Version)

		var desc strings.Builder
		fmt.Fprintf(&desc, "%%NAME%%\n%s\n\n", pkg.Name)
		if pkg.Base != "" {
			fmt.Fprintf(&desc, "%%BASE%%\n%s\n\n", pkg.Base)
		}
		fmt.Fprintf(&desc, "%%VERSION%%\n%s\n\n", pkg.Version)
		architecture := pkg.Architecture
		if architecture == "" {
			architecture = coreRepo.Architecture
		}
		fmt.Fprintf(&desc, "%%ARCH%%\n%s\n\n", architecture)
		if pkg.Description != "" {
			fmt.Fprintf(&desc, "%%DESC%%\n%s\n\n", pkg.Description)
		}
		if pkg.URL != "" {
			fmt.Fprintf(&desc, "%%URL%%\n%s\n\n", pkg.URL)
		}
		fmt.Fprintf(&desc, "%%BUILDDATE%%\n%d\n\n", pkg.BuildDate)
		fmt.Fprintf(&desc, "%%CSIZE%%\n%d\n\n", pkg.CompressedSize)
		fmt.Fprintf(&desc, "%%ISIZE%%\n%d\n\n", pkg.InstalledSize)
		if pkg.PackagerName != "" {
			if pkg.PackagerEmail != "" {
				fmt.Fprintf(&desc, "%%PACKAGER%%\n%s <%s>\n\n", pkg.PackagerName, pkg.PackagerEmail)
			} else {
				fmt.Fprintf(&desc, "%%PACKAGER%%\n%s\n\n", pkg.PackagerName)
			}
		}
		for _, l := range pkg.Licenses {
			fmt.Fprintf(&desc, "%%LICENSE%%\n%s\n\n", l)
		}
		if len(pkg.Groups) > 0 {
			desc.WriteString("%GROUPS%\n")
			for _, g := range pkg.Groups {
				fmt.Fprintf(&desc, "%s\n", g)
			}
			desc.WriteString("\n")
		}
		for _, relType := range []string{"depends", "optdepends", "makedepends", "checkdepends", "conflicts", "replaces", "provides"} {
			var rels []string
			for _, r := range pkg.Relations {
				if r.Type == relType {
					s := r.TargetName
					if r.VersionConstraint != "" {
						op := map[string]string{"EQ": "=", "GE": ">=", "GT": ">", "LE": "<=", "LT": "<"}[r.VersionConstraint]
						s += op + r.TargetVersion
					}
					rels = append(rels, s)
				}
			}
			if len(rels) > 0 {
				fmt.Fprintf(&desc, "%%%s%%\n", strings.ToUpper(relType))
				for _, r := range rels {
					fmt.Fprintf(&desc, "%s\n", r)
				}
				desc.WriteString("\n")
			}
		}

		descBytes := desc.String()
		if err := tw.WriteHeader(&tar.Header{Name: dir + "/desc", Size: int64(len(descBytes)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(descBytes)); err != nil {
			t.Fatal(err)
		}

		if len(pkg.Files) > 0 {
			filesContent := "%FILES%\n" + strings.Join(pkg.Files, "\n") + "\n\n"
			if err := tw.WriteHeader(&tar.Header{Name: dir + "/files", Size: int64(len(filesContent)), Mode: 0o644}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(filesContent)); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func syncPackagesForTest(ctx context.Context, db *sql.DB, repo repoConfig, r io.Reader) error {
	return syncRepositories(ctx, db, []fetchedRepo{{repo: repo, body: io.NopCloser(r)}})
}

func TestSyncRepositoriesRollsBackOnLaterFailure(t *testing.T) {
	db := setupSyncDB(t)
	extra := repoConfig{Name: "extra", Architecture: "x86_64"}
	if err := ensureRepository(t.Context(), db, extra); err != nil {
		t.Fatal(err)
	}
	archive := packagesToArchive(t, []pacmandb.Package{{Name: "bash", Version: "1", Files: []string{"usr/bin/bash"}}})
	err := syncRepositories(t.Context(), db, []fetchedRepo{
		{repo: coreRepo, body: io.NopCloser(archive), etag: "v1"},
		{repo: extra, body: io.NopCloser(strings.NewReader("broken"))},
	})
	if err == nil {
		t.Fatal("expected invalid archive error")
	}

	var count int
	var etag string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM package), etag FROM repository WHERE name = 'core'`).Scan(&count, &etag); err != nil {
		t.Fatal(err)
	}
	if count != 0 || etag != "" {
		t.Fatalf("partial update: %d packages, etag %q", count, etag)
	}
}

func TestSyncRejectsIncompleteStableRepository(t *testing.T) {
	db := setupSyncDB(t)
	initial := []pacmandb.Package{{Name: "bash", Version: "1", Files: []string{"usr/bin/bash"}}, {Name: "linux", Version: "1"}, {Name: "glibc", Version: "1"}}
	if err := syncPackagesForTest(t.Context(), db, coreRepo, packagesToArchive(t, initial)); err != nil {
		t.Fatal(err)
	}
	withoutFiles := []pacmandb.Package{{Name: "bash", Version: "2"}, {Name: "linux", Version: "2"}}
	for _, incomplete := range [][]pacmandb.Package{nil, initial[:1], withoutFiles} {
		if err := syncPackagesForTest(t.Context(), db, coreRepo, packagesToArchive(t, incomplete)); err == nil {
			t.Fatalf("accepted %d packages", len(incomplete))
		}
		var count int
		if err := db.QueryRow("SELECT count(*) FROM package").Scan(&count); err != nil || count != len(initial) {
			t.Fatalf("expected original packages, got %d, err %v", count, err)
		}
	}
}

func TestSyncAllowsEmptyTestingRepository(t *testing.T) {
	db := setupSyncDB(t)
	repo := repoConfig{Name: "core-testing", Architecture: "x86_64", Testing: true}
	if err := ensureRepository(t.Context(), db, repo); err != nil {
		t.Fatal(err)
	}
	if err := syncPackagesForTest(t.Context(), db, repo, packagesToArchive(t, nil)); err != nil {
		t.Fatal(err)
	}
}

func TestSyncPreservesPopularity(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	initial := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.7-1", Description: "The Linux kernel", Files: []string{"boot/vmlinuz-linux"}},
		{Name: "bash", Base: "bash", Version: "5.2-1", Description: "GNU Bourne Again shell"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, initial)); err != nil {
		t.Fatal(err)
	}

	// Simulate popularity update (as done monthly by update-package-popularities)
	if _, err := db.Exec(`UPDATE package SET popularity_recent = 42.5, popularity_count = 100, popularity_samples = 200 WHERE name = 'linux'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE package SET popularity_recent = 30.0, popularity_count = 80, popularity_samples = 200 WHERE name = 'bash'`); err != nil {
		t.Fatal(err)
	}

	// Re-sync with updated version (as done every 5 minutes by update-packages)
	updated := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.8-1", Description: "The Linux kernel", Files: []string{"boot/vmlinuz-linux"}},
		{Name: "bash", Base: "bash", Version: "5.2-1", Description: "GNU Bourne Again shell"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, updated)); err != nil {
		t.Fatal(err)
	}

	var version string
	var popRecent float64
	var popCount, popSamples int
	err := db.QueryRow(`SELECT version, popularity_recent, popularity_count, popularity_samples FROM package WHERE name = 'linux'`).
		Scan(&version, &popRecent, &popCount, &popSamples)
	if err != nil {
		t.Fatal(err)
	}
	if version != "6.6.8-1" {
		t.Errorf("version not updated: got %q", version)
	}
	if popRecent != 42.5 || popCount != 100 || popSamples != 200 {
		t.Errorf("popularity lost: got recent=%v count=%d samples=%d", popRecent, popCount, popSamples)
	}
}

func TestSyncRemovesStalePackages(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	initial := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.7-1", Files: []string{"boot/vmlinuz-linux"}},
		{Name: "bash", Base: "bash", Version: "5.2-1"},
		{Name: "removed-pkg", Base: "removed-pkg", Version: "1.0-1"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, initial)); err != nil {
		t.Fatal(err)
	}

	// Sync again without removed-pkg
	updated := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.7-1", Files: []string{"boot/vmlinuz-linux"}},
		{Name: "bash", Base: "bash", Version: "5.2-1"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, updated)); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM package WHERE repository_id = 1`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("expected 2 packages after removal, got %d", count)
	}

	err := db.QueryRow(`SELECT id FROM package WHERE name = 'removed-pkg'`).Scan(new(int))
	if err != sql.ErrNoRows {
		t.Error("removed-pkg should have been deleted")
	}
}

func TestSyncAddsNewPackagesWithZeroPopularity(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	initial := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.7-1", Files: []string{"boot/vmlinuz-linux"}},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, initial)); err != nil {
		t.Fatal(err)
	}

	// Sync with an additional new package
	updated := []pacmandb.Package{
		{Name: "linux", Base: "linux", Version: "6.6.7-1", Files: []string{"boot/vmlinuz-linux"}},
		{Name: "new-pkg", Base: "new-pkg", Version: "1.0-1"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, updated)); err != nil {
		t.Fatal(err)
	}

	var popRecent float64
	var popCount, popSamples int
	err := db.QueryRow(`SELECT popularity_recent, popularity_count, popularity_samples FROM package WHERE name = 'new-pkg'`).
		Scan(&popRecent, &popCount, &popSamples)
	if err != nil {
		t.Fatal(err)
	}
	if popRecent != 0 || popCount != 0 || popSamples != 0 {
		t.Errorf("new package should have zero popularity, got recent=%v count=%d samples=%d", popRecent, popCount, popSamples)
	}
}

func TestSyncConsistentWithUpstream(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	v1 := []pacmandb.Package{
		{
			Name: "linux", Base: "linux", Version: "6.6.7-1", Description: "The Linux kernel",
			URL: "https://kernel.org", BuildDate: 1700300000, CompressedSize: 100, InstalledSize: 200,
			PackagerName: "Jan", PackagerEmail: "jan@example.com",
			Licenses: []string{"GPL2"}, Groups: []string{"base"},
			Relations: []pacmandb.Relation{
				{Type: "depends", TargetName: "glibc"},
				{Type: "provides", TargetName: "linux-api-headers"},
			},
			Files: []string{"/boot/vmlinuz"},
		},
		{Name: "bash", Base: "bash", Version: "5.2-1"},
		{Name: "to-be-removed", Base: "to-be-removed", Version: "1.0-1"},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, v1)); err != nil {
		t.Fatal(err)
	}

	// Simulate state after popularity update + time passing
	if _, err := db.Exec(`UPDATE package SET popularity_recent = 50.0 WHERE name = 'linux'`); err != nil {
		t.Fatal(err)
	}

	// v2: linux updated, bash unchanged, to-be-removed gone, new-pkg added
	v2 := []pacmandb.Package{
		{
			Name: "linux", Base: "linux", Version: "6.6.8-1", Description: "The Linux kernel",
			URL: "https://kernel.org", BuildDate: 1700400000, CompressedSize: 110, InstalledSize: 210,
			PackagerName: "Jan", PackagerEmail: "jan@example.com",
			Licenses: []string{"GPL2"}, Groups: []string{"base"},
			Relations: []pacmandb.Relation{
				{Type: "depends", TargetName: "glibc"},
				{Type: "depends", TargetName: "kmod"},
			},
			Files: []string{"/boot/vmlinuz", "/boot/initramfs"},
		},
		{Name: "bash", Base: "bash", Version: "5.2-1"},
		{
			Name: "new-pkg", Base: "new-pkg", Version: "1.0-1",
			Relations: []pacmandb.Relation{{Type: "depends", TargetName: "glibc"}},
		},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, v2)); err != nil {
		t.Fatal(err)
	}

	scanRow := func(query string, dest ...any) {
		t.Helper()
		if err := db.QueryRow(query).Scan(dest...); err != nil {
			t.Fatalf("query %q: %v", query[:40], err)
		}
	}

	// Verify exact package count
	var count int
	scanRow(`SELECT COUNT(*) FROM package WHERE repository_id = 1`, &count)
	if count != 3 {
		t.Fatalf("expected 3 packages, got %d", count)
	}

	// Verify removed package is gone
	err := db.QueryRow(`SELECT id FROM package WHERE name = 'to-be-removed'`).Scan(new(int))
	if err != sql.ErrNoRows {
		t.Error("to-be-removed should not exist")
	}

	// Verify linux was updated with correct metadata
	var version, desc string
	var buildDate, compSize, instSize int64
	if err := db.QueryRow(`SELECT version, description, build_date, compressed_size, installed_size FROM package WHERE name = 'linux'`).
		Scan(&version, &desc, &buildDate, &compSize, &instSize); err != nil {
		t.Fatal(err)
	}
	if version != "6.6.8-1" || buildDate != 1700400000 || compSize != 110 || instSize != 210 {
		t.Errorf("linux metadata mismatch: version=%s buildDate=%d compSize=%d instSize=%d", version, buildDate, compSize, instSize)
	}

	// Verify popularity preserved
	var popRecent float64
	scanRow(`SELECT popularity_recent FROM package WHERE name = 'linux'`, &popRecent)
	if popRecent != 50.0 {
		t.Errorf("linux popularity lost: got %v", popRecent)
	}

	// Verify relations match v2 exactly
	var linuxRels, bashRels, newPkgRels int
	scanRow(`SELECT COUNT(*) FROM package_relation WHERE package_id = (SELECT id FROM package WHERE name = 'linux')`, &linuxRels)
	scanRow(`SELECT COUNT(*) FROM package_relation WHERE package_id = (SELECT id FROM package WHERE name = 'bash')`, &bashRels)
	scanRow(`SELECT COUNT(*) FROM package_relation WHERE package_id = (SELECT id FROM package WHERE name = 'new-pkg')`, &newPkgRels)
	if linuxRels != 2 {
		t.Errorf("linux should have 2 relations (old provides removed), got %d", linuxRels)
	}
	if bashRels != 0 {
		t.Errorf("bash should have 0 relations, got %d", bashRels)
	}
	if newPkgRels != 1 {
		t.Errorf("new-pkg should have 1 relation, got %d", newPkgRels)
	}

	// Verify no orphaned relations from removed package
	var orphanRels int
	scanRow(`SELECT COUNT(*) FROM package_relation WHERE package_id NOT IN (SELECT id FROM package)`, &orphanRels)
	if orphanRels != 0 {
		t.Errorf("found %d orphaned relations", orphanRels)
	}

	// Verify files match v2 exactly
	var fileList string
	scanRow(`SELECT file_list FROM files WHERE package_id = (SELECT id FROM package WHERE name = 'linux')`, &fileList)
	if fileList != "/boot/vmlinuz\n/boot/initramfs" {
		t.Errorf("linux files mismatch: %q", fileList)
	}
	var fileCount int
	scanRow(`SELECT COUNT(*) FROM files WHERE package_id IN (SELECT id FROM package WHERE repository_id = 1)`, &fileCount)
	if fileCount != 1 {
		t.Errorf("expected 1 files entry (only linux has files), got %d", fileCount)
	}

	// Verify no orphaned files
	var orphanFiles int
	scanRow(`SELECT COUNT(*) FROM files WHERE package_id NOT IN (SELECT id FROM package)`, &orphanFiles)
	if orphanFiles != 0 {
		t.Errorf("found %d orphaned files", orphanFiles)
	}

	// Verify FTS finds the updated package
	var ftsName string
	if err := db.QueryRow(`SELECT name FROM package_fts WHERE package_fts MATCH '"linux"'`).Scan(&ftsName); err != nil {
		t.Fatal(err)
	}
	if ftsName != "linux" {
		t.Errorf("FTS match for linux: got %q", ftsName)
	}

	// Verify removed package is not in FTS
	err = db.QueryRow(`SELECT name FROM package_fts WHERE package_fts MATCH '"to-be-removed"'`).Scan(new(string))
	if err != sql.ErrNoRows {
		t.Error("to-be-removed should not be in FTS index")
	}

	// Verify new package is in FTS
	if err := db.QueryRow(`SELECT name FROM package_fts WHERE package_fts MATCH '"new-pkg"'`).Scan(&ftsName); err != nil {
		t.Fatalf("new-pkg not found in FTS: %v", err)
	}
}

func makeTestArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchRepositoryUsesETag(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	archive := makeTestArchive(t, map[string]string{
		"bash-5.2-1/files": "%FILES%\nusr/bin/bash\n\n",
		"bash-5.2-1/desc":  "%NAME%\nbash\n\n%VERSION%\n5.2-1\n\n%ARCH%\nx86_64\n\n%DESC%\nshell\n\n%BUILDDATE%\n1000\n\n%CSIZE%\n100\n\n%ISIZE%\n200\n\n%PACKAGER%\nTest\n\n",
	})

	requestCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	repo := repoConfig{Name: "core", Architecture: "x86_64"}

	// First fetch: no stored ETag, should download
	f, err := fetchRepository(ctx, db, srv.Client(), srv.URL+"/", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !f.changed {
		t.Fatal("first fetch: expected changed=true")
	}
	if f.etag != `"v1"` {
		t.Errorf("first fetch: etag = %q, want %q", f.etag, `"v1"`)
	}
	if err := syncRepositories(ctx, db, []fetchedRepo{f}); err != nil {
		t.Fatal(err)
	}
	_ = f.body.Close()

	// Second fetch: stored ETag matches, should get 304
	f, err = fetchRepository(ctx, db, srv.Client(), srv.URL+"/", repo)
	if err != nil {
		t.Fatal(err)
	}
	if f.changed {
		_ = f.body.Close()
		t.Error("second fetch: expected changed=false on 304")
	}
	if requestCount != 2 {
		t.Errorf("expected 2 requests, got %d", requestCount)
	}
}

func TestFetchRepositoryHandlesChangedContent(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	archiveV1 := makeTestArchive(t, map[string]string{
		"bash-5.2-1/files": "%FILES%\nusr/bin/bash\n\n",
		"bash-5.2-1/desc":  "%NAME%\nbash\n\n%VERSION%\n5.2-1\n\n%ARCH%\nx86_64\n\n%DESC%\nshell\n\n%BUILDDATE%\n1000\n\n%CSIZE%\n100\n\n%ISIZE%\n200\n\n%PACKAGER%\nTest\n\n",
	})
	archiveV2 := makeTestArchive(t, map[string]string{
		"bash-5.3-1/files": "%FILES%\nusr/bin/bash\n\n",
		"bash-5.3-1/desc":  "%NAME%\nbash\n\n%VERSION%\n5.3-1\n\n%ARCH%\nx86_64\n\n%DESC%\nshell\n\n%BUILDDATE%\n2000\n\n%CSIZE%\n100\n\n%ISIZE%\n200\n\n%PACKAGER%\nTest\n\n",
	})

	currentEtag := `"v1"`
	currentArchive := archiveV1

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == currentEtag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", currentEtag)
		_, _ = w.Write(currentArchive)
	}))
	defer srv.Close()

	repo := repoConfig{Name: "core", Architecture: "x86_64"}

	// First fetch
	f, err := fetchRepository(ctx, db, srv.Client(), srv.URL+"/", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !f.changed {
		t.Fatal("v1: expected changed")
	}
	if err := syncRepositories(ctx, db, []fetchedRepo{f}); err != nil {
		t.Fatal(err)
	}
	_ = f.body.Close()
	var version string
	if err := db.QueryRow(`SELECT version FROM package WHERE name = 'bash'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "5.2-1" {
		t.Errorf("v1: version = %q", version)
	}

	// Update upstream
	currentEtag = `"v2"`
	currentArchive = archiveV2

	// Fetch again: old ETag doesn't match, should get new content
	f, err = fetchRepository(ctx, db, srv.Client(), srv.URL+"/", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !f.changed {
		t.Fatal("v2: expected changed")
	}
	if err := syncRepositories(ctx, db, []fetchedRepo{f}); err != nil {
		t.Fatal(err)
	}
	_ = f.body.Close()

	if err := db.QueryRow(`SELECT version FROM package WHERE name = 'bash'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "5.3-1" {
		t.Errorf("v2: version = %q", version)
	}
	if f.etag != `"v2"` {
		t.Errorf("v2: etag = %q", f.etag)
	}
}

func TestSyncPreservesRelationsAndFiles(t *testing.T) {
	db := setupSyncDB(t)
	ctx := context.Background()

	packages := []pacmandb.Package{
		{
			Name: "linux", Base: "linux", Version: "6.6.7-1",
			Relations: []pacmandb.Relation{
				{Type: "depends", TargetName: "glibc"},
				{Type: "provides", TargetName: "linux-lts"},
			},
			Files: []string{"/boot/vmlinuz-linux", "/usr/lib/modules/6.6.7"},
		},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, packages)); err != nil {
		t.Fatal(err)
	}

	// Re-sync with updated relations
	updated := []pacmandb.Package{
		{
			Name: "linux", Base: "linux", Version: "6.6.8-1",
			Relations: []pacmandb.Relation{
				{Type: "depends", TargetName: "glibc"},
				{Type: "depends", TargetName: "kmod"},
				{Type: "provides", TargetName: "linux-lts"},
			},
			Files: []string{"/boot/vmlinuz-linux", "/usr/lib/modules/6.6.8"},
		},
	}
	if err := syncPackagesForTest(ctx, db, coreRepo, packagesToArchive(t, updated)); err != nil {
		t.Fatal(err)
	}

	var relCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM package_relation WHERE package_id = (SELECT id FROM package WHERE name = 'linux')`).Scan(&relCount); err != nil {
		t.Fatal(err)
	}
	if relCount != 3 {
		t.Errorf("expected 3 relations after update, got %d", relCount)
	}

	var fileList string
	if err := db.QueryRow(`SELECT file_list FROM files WHERE package_id = (SELECT id FROM package WHERE name = 'linux')`).Scan(&fileList); err != nil {
		t.Fatal(err)
	}
	if fileList != "/boot/vmlinuz-linux\n/usr/lib/modules/6.6.8" {
		t.Errorf("unexpected file list: %q", fileList)
	}
}
