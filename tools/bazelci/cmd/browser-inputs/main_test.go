package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checksum(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func testInputs(t *testing.T, root, url string, packages []archive) []string {
	t.Helper()
	data, err := json.Marshal(packageLock{Architecture: "amd64", Packages: packages})
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(root, "packages.lock.json")
	tools := filepath.Join(root, "ci-tools.yaml")
	writeTestFile(t, lock, string(data))
	writeTestFile(t, tools, fmt.Sprintf("pins:\n  - name: pgdg-key\n    url: %s/key\n    digest: %s\n", url, checksum("the PGDG key")))
	return []string{"--lock", lock, "--ci-tools", tools, "--out", filepath.Join(root, "out")}
}

func testArchive(url, filename, contents string) archive {
	return archive{
		Name: "package", Version: "1", Architecture: "amd64", Filename: filename,
		Size: int64(len(contents)), SHA256: checksum(contents), URLs: []string{url},
	}
}

func runTestCommand(t *testing.T, args []string, wantStatus int) {
	t.Helper()
	var stderr bytes.Buffer
	status := run(args, &stderr)
	if status != wantStatus {
		t.Fatalf("run(%q) = %d, stderr = %q; want %d", args, status, stderr.String(), wantStatus)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a real regular file: %s", path, info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Errorf("%s = %q, want %q", path, data, want)
	}
}

func TestPrepare(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.deb":
			fmt.Fprint(w, "original archive a")
		case "/b.deb":
			fmt.Fprint(w, "original archive b")
		case "/key":
			fmt.Fprint(w, "the PGDG key")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	// Distinct lock filenames may name identical bytes; every entry must survive staging.
	packages := []archive{
		testArchive(server.URL+"/a.deb", "a_1%3a1_amd64.deb", "original archive a"),
		testArchive(server.URL+"/b.deb", "b.deb", "original archive b"),
		testArchive(server.URL+"/a.deb", "a_1:1_amd64.deb", "original archive a"),
	}
	packages[1].Architecture = "all"
	for _, mode := range []string{"prepare", "stage"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			args := append([]string{mode}, testInputs(t, root, server.URL, packages)...)
			if mode == "stage" {
				for index, contents := range []string{"original archive a", "original archive b", "original archive a"} {
					writeTestFile(t, filepath.Join(root, "source/debs", packages[index].Filename), contents)
				}
				writeTestFile(t, filepath.Join(root, "source/key.asc"), "the PGDG key")
				args = append(args, "--debs-dir", filepath.Join(root, "source/debs"), "--pgdg-key", filepath.Join(root, "source/key.asc"))
			}
			runTestCommand(t, args, 0)
			var manifest strings.Builder
			for index, contents := range []string{"original archive a", "original archive b", "original archive a"} {
				filename := fmt.Sprintf("%d-%s.deb", index, checksum(contents))
				assertFile(t, filepath.Join(root, "out/debs", filename), contents)
				fmt.Fprintf(&manifest, "%s  debs/%s\n", checksum(contents), filename)
			}
			entries, err := os.ReadDir(filepath.Join(root, "out/debs"))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(packages) {
				t.Fatalf("staged %d archives, want %d", len(entries), len(packages))
			}
			assertFile(t, filepath.Join(root, "out/apt.postgresql.org.asc"), "the PGDG key")
			assertFile(t, filepath.Join(root, "out/manifest.sha256"), manifest.String())
		})
	}
}

func TestBuildInputs(t *testing.T) {
	contents := map[string]string{
		"runtime.deb": "runtime", "build.deb": "compiler dependencies",
		"postgresql-server-dev-18_1_amd64.deb": "server headers",
		"pg_textsearch-commit.tar.gz":          "extension source",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			fmt.Fprint(w, "the PGDG key")
		} else if body, ok := contents[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			fmt.Fprint(w, body)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	header := testArchive(server.URL+"/postgresql-server-dev-18_1_amd64.deb", "postgresql-server-dev-18_1_amd64.deb", contents["postgresql-server-dev-18_1_amd64.deb"])
	source := testArchive(server.URL+"/pg_textsearch-commit.tar.gz", "pg_textsearch-commit.tar.gz", contents["pg_textsearch-commit.tar.gz"])
	source.Architecture = "all"
	lock := packageLock{
		Architecture:     "amd64",
		Packages:         []archive{testArchive(server.URL+"/runtime.deb", "runtime.deb", contents["runtime.deb"])},
		BuildPackages:    []archive{testArchive(server.URL+"/build.deb", "build.deb", contents["build.deb"])},
		ServerDevPackage: &header,
		SourceArchives:   []archive{source},
	}
	for _, mode := range []string{"prepare", "stage"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			args := append([]string{mode}, testInputs(t, root, server.URL, lock.Packages)...)
			data, err := json.Marshal(lock)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, args[2], string(data))
			if mode == "stage" {
				for filename, body := range contents {
					writeTestFile(t, filepath.Join(root, "archives", filename), body)
				}
				writeTestFile(t, filepath.Join(root, "key.asc"), "the PGDG key")
				args = append(args, "--debs-dir", filepath.Join(root, "archives"), "--pgdg-key", filepath.Join(root, "key.asc"))
			}
			runTestCommand(t, args, 0)
			var runtime, build strings.Builder
			for _, input := range lock.inputs() {
				assertFile(t, filepath.Join(root, "out", input.path), contents[input.Filename])
				manifest := &build
				if strings.HasPrefix(input.path, "debs/") {
					manifest = &runtime
				}
				fmt.Fprintf(manifest, "%s  %s\n", input.SHA256, input.path)
			}
			assertFile(t, filepath.Join(root, "out/manifest.sha256"), runtime.String())
			assertFile(t, filepath.Join(root, "out/build-manifest.sha256"), build.String())
		})
	}
	for _, directory := range []string{"build-debs", "headers-deb", "sources"} {
		t.Run("stale/"+directory, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, directory, "stale"), "unverified")
			if err := stageInputs("stage", lock, keyPin{}, "", "", root); err == nil {
				t.Fatal("accepted a stale build input")
			}
		})
	}
	for _, input := range lock.inputs()[1:] {
		t.Run("corrupt/"+input.path, func(t *testing.T) {
			root := t.TempDir()
			for filename, body := range contents {
				writeTestFile(t, filepath.Join(root, "archives", filename), body)
			}
			writeTestFile(t, filepath.Join(root, "archives", input.Filename), "corrupt")
			writeTestFile(t, filepath.Join(root, "out/build-manifest.sha256"), "old manifest")
			if err := stageInputs("stage", lock, keyPin{}, filepath.Join(root, "archives"), "", filepath.Join(root, "out")); err == nil {
				t.Fatal("accepted a corrupt build input")
			}
			for _, manifest := range []string{"manifest.sha256", "build-manifest.sha256"} {
				if _, err := os.Stat(filepath.Join(root, "out", manifest)); !os.IsNotExist(err) {
					t.Fatalf("failed staging retained %s: %v", manifest, err)
				}
			}
		})
	}
}

// The PostgreSQL image's lock installs no runtime package and holds only its compile's inputs.
// A compiler archive's locked filename keeps its epoch's %3a, and Apt reads a digest-named copy.
func TestBuildOnlyInputs(t *testing.T) {
	contents := map[string]string{
		"libcrypt-dev_1%3a4.4.33-2_amd64.deb":  "compiler dependency",
		"postgresql-server-dev-18_1_amd64.deb": "server headers",
		"pg_textsearch-commit.tar.gz":          "extension source",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/compiler":
			fmt.Fprint(w, contents["libcrypt-dev_1%3a4.4.33-2_amd64.deb"])
		case "/headers":
			fmt.Fprint(w, contents["postgresql-server-dev-18_1_amd64.deb"])
		case "/source":
			fmt.Fprint(w, contents["pg_textsearch-commit.tar.gz"])
		case "/key":
			fmt.Fprint(w, "the PGDG key")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	compiler := testArchive(server.URL+"/compiler", "libcrypt-dev_1%3a4.4.33-2_amd64.deb", contents["libcrypt-dev_1%3a4.4.33-2_amd64.deb"])
	header := testArchive(server.URL+"/headers", "postgresql-server-dev-18_1_amd64.deb", contents["postgresql-server-dev-18_1_amd64.deb"])
	source := testArchive(server.URL+"/source", "pg_textsearch-commit.tar.gz", contents["pg_textsearch-commit.tar.gz"])
	source.Architecture = "all"
	lock := packageLock{
		Architecture:     "amd64",
		Packages:         []archive{},
		BuildPackages:    []archive{compiler},
		ServerDevPackage: &header,
		SourceArchives:   []archive{source},
	}
	installed := "build-debs/0-" + compiler.SHA256 + ".deb"
	manifest := fmt.Sprintf("%s  %s\n%s  headers-deb/%s\n%s  sources/%s\n",
		compiler.SHA256, installed, header.SHA256, header.Filename, source.SHA256, source.Filename)
	for _, mode := range []string{"prepare", "stage"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			args := append([]string{mode}, testInputs(t, root, server.URL, nil)...)
			data, err := json.Marshal(lock)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, args[2], string(data))
			if mode == "stage" {
				for filename, body := range contents {
					writeTestFile(t, filepath.Join(root, "archives", filename), body)
				}
				writeTestFile(t, filepath.Join(root, "key.asc"), "the PGDG key")
				args = append(args, "--debs-dir", filepath.Join(root, "archives"), "--pgdg-key", filepath.Join(root, "key.asc"))
			}
			runTestCommand(t, args, 0)
			assertFile(t, filepath.Join(root, "out", installed), contents[compiler.Filename])
			for directory, want := range map[string]int{"debs": 0, "build-debs": 1} {
				entries, err := os.ReadDir(filepath.Join(root, "out", directory))
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != want {
					t.Fatalf("%s holds %d archives, want %d", directory, len(entries), want)
				}
			}
			assertFile(t, filepath.Join(root, "out/manifest.sha256"), "")
			assertFile(t, filepath.Join(root, "out/build-manifest.sha256"), manifest)
		})
	}
	t.Run("no archive", func(t *testing.T) {
		root := t.TempDir()
		runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, nil)...), 1)
		if _, err := os.Stat(filepath.Join(root, "out/manifest.sha256")); !os.IsNotExist(err) {
			t.Fatalf("a lock with no archive wrote a manifest: %v", err)
		}
	})
}

func TestReadInputsBuildValidation(t *testing.T) {
	for _, field := range []string{"build_packages", "server_dev_package", "source_archives"} {
		for _, invalid := range []string{"filename", "architecture", "size", "sha256", "urls"} {
			t.Run(field+"/"+invalid, func(t *testing.T) {
				root := t.TempDir()
				pkg := testArchive("https://example.invalid/input", "build.deb", "build input")
				if field == "source_archives" {
					pkg.Filename, pkg.Architecture = "source.tar.gz", "all"
				}
				switch invalid {
				case "filename":
					pkg.Filename = "../" + pkg.Filename
				case "architecture":
					pkg.Architecture = "arm64"
				case "size":
					pkg.Size = 0
				case "sha256":
					pkg.SHA256 = "not a checksum"
				case "urls":
					pkg.URLs = nil
				}
				args := testInputs(t, root, "https://example.invalid", []archive{
					testArchive("https://example.invalid/runtime", "runtime.deb", "runtime"),
				})
				lock := packageLock{Architecture: "amd64", Packages: []archive{
					testArchive("https://example.invalid/runtime", "runtime.deb", "runtime"),
				}}
				switch field {
				case "build_packages":
					lock.BuildPackages = []archive{pkg}
				case "server_dev_package":
					lock.ServerDevPackage = &pkg
				case "source_archives":
					lock.SourceArchives = []archive{pkg}
				}
				data, err := json.Marshal(lock)
				if err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, args[1], string(data))
				if _, _, err := readInputs(args[1], args[3]); err == nil {
					t.Fatal("readInputs accepted an invalid build input")
				}
			})
		}
	}
}

func TestPrepareFallbackOnHTTP503(t *testing.T) {
	var first, second atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			first.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/fallback":
			second.Add(1)
			fmt.Fprint(w, "original archive")
		case "/key":
			fmt.Fprint(w, "the PGDG key")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pkg := testArchive(server.URL+"/primary", "a.deb", "original archive")
	pkg.URLs = append(pkg.URLs, server.URL+"/fallback")
	root := t.TempDir()
	runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, []archive{pkg})...), 0)
	if first.Load() != 4 || second.Load() != 1 {
		t.Fatalf("URL requests: primary=%d fallback=%d, want four primary attempts then one fallback", first.Load(), second.Load())
	}
	assertFile(t, filepath.Join(root, "out/debs", "0-"+pkg.SHA256+".deb"), "original archive")
}

func TestPrepareRejectsMismatchWithoutFallback(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"SHA256", "corrupted bytes!"},
		{"size short", "short"},
		{"size long", "original archive plus unexpected bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first, second atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/fallback":
					second.Add(1)
					fmt.Fprint(w, "original archive")
				case "/key":
					fmt.Fprint(w, "the PGDG key")
				default:
					first.Add(1)
					fmt.Fprint(w, tc.body)
				}
			}))
			defer server.Close()
			pkg := testArchive(server.URL+"/primary", "a.deb", "original archive")
			pkg.URLs = append(pkg.URLs, server.URL+"/fallback")
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "out/manifest.sha256"), "previous manifest\n")
			runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, []archive{pkg})...), 1)
			if first.Load() != 1 || second.Load() != 0 {
				t.Fatalf("URL requests after a mismatch: primary=%d fallback=%d, want one primary and no fallback", first.Load(), second.Load())
			}
			if _, err := os.Stat(filepath.Join(root, "out/debs", "0-"+pkg.SHA256+".deb")); !os.IsNotExist(err) {
				t.Fatalf("rejected archive was exposed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "out/manifest.sha256")); !os.IsNotExist(err) {
				t.Fatalf("failed preparation retained a manifest: %v", err)
			}
		})
	}
}

func TestPrepareRejectsKeyDigestMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			fmt.Fprint(w, "another key")
		} else {
			fmt.Fprint(w, "original archive")
		}
	}))
	defer server.Close()
	root := t.TempDir()
	pkg := testArchive(server.URL+"/a.deb", "a.deb", "original archive")
	runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, []archive{pkg})...), 1)
	if _, err := os.Stat(filepath.Join(root, "out/manifest.sha256")); !os.IsNotExist(err) {
		t.Fatalf("failed preparation wrote a manifest: %v", err)
	}
}

func TestStageDereferencesSymlinks(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "real/debs/a.deb"), "original archive")
	writeTestFile(t, filepath.Join(root, "real/key.asc"), "the PGDG key")
	if err := os.Symlink("real/debs", filepath.Join(root, "debs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/key.asc", filepath.Join(root, "key.asc")); err != nil {
		t.Fatal(err)
	}
	// The stage path must never contact the URLs in its lock or key pin.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("stage contacted %s", r.URL)
		http.Error(w, "stage must be offline", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	pkg := testArchive(server.URL+"/a.deb", "a.deb", "original archive")
	args := append([]string{"stage"}, testInputs(t, root, server.URL, []archive{pkg})...)
	args = append(args, "--debs-dir", filepath.Join(root, "debs"), "--pgdg-key", filepath.Join(root, "key.asc"))
	runTestCommand(t, args, 0)
	assertFile(t, filepath.Join(root, "out/debs", "0-"+pkg.SHA256+".deb"), "original archive")
	assertFile(t, filepath.Join(root, "out/apt.postgresql.org.asc"), "the PGDG key")
	assertFile(t, filepath.Join(root, "out/manifest.sha256"), pkg.SHA256+"  debs/0-"+pkg.SHA256+".deb\n")
}

func TestStageRejectsMissingOrCorruptInputs(t *testing.T) {
	for _, tc := range []struct {
		name, archive, key string
	}{
		{"missing archive", "", "the PGDG key"},
		{"archive digest", "corrupted bytes!", "the PGDG key"},
		{"archive size", "short", "the PGDG key"},
		{"missing key", "original archive", ""},
		{"key digest", "original archive", "another key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.archive != "" {
				writeTestFile(t, filepath.Join(root, "debs/a.deb"), tc.archive)
			}
			if tc.key != "" {
				writeTestFile(t, filepath.Join(root, "key.asc"), tc.key)
			}
			pkg := testArchive("http://127.0.0.1:1/a.deb", "a.deb", "original archive")
			writeTestFile(t, filepath.Join(root, "out/manifest.sha256"), "previous manifest\n")
			args := append([]string{"stage"}, testInputs(t, root, "http://127.0.0.1:1", []archive{pkg})...)
			args = append(args, "--debs-dir", filepath.Join(root, "debs"), "--pgdg-key", filepath.Join(root, "key.asc"))
			runTestCommand(t, args, 1)
			if _, err := os.Stat(filepath.Join(root, "out/manifest.sha256")); !os.IsNotExist(err) {
				t.Fatalf("failed staging retained a manifest: %v", err)
			}
		})
	}
}

func TestReadInputsValidation(t *testing.T) {
	for _, tc := range []struct {
		name, filename, architecture string
		duplicate                    bool
	}{
		{"traversal", "../a.deb", "amd64", false},
		{"absolute", "/a.deb", "amd64", false},
		{"path component", "debs/a.deb", "amd64", false},
		{"backslash", `..\a.deb`, "amd64", false},
		{"carriage return", "a\r.deb", "amd64", false},
		{"line feed", "a\n.deb", "amd64", false},
		{"duplicate", "a.deb", "amd64", true},
		{"extension", "a.tar", "amd64", false},
		{"architecture", "a.deb", "arm64", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := testArchive("https://example.invalid/a.deb", tc.filename, "original archive")
			pkg.Architecture = tc.architecture
			packages := []archive{pkg}
			if tc.duplicate {
				packages = append(packages, pkg)
			}
			args := testInputs(t, t.TempDir(), "https://example.invalid", packages)
			_, _, err := readInputs(args[1], args[3])
			if err == nil {
				t.Fatal("readInputs accepted an invalid package lock")
			}
		})
	}
}

func TestPrepareRetriesTransientHTTPError(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/key" {
					fmt.Fprint(w, "the PGDG key")
				} else if attempts.Add(1) == 1 {
					http.Error(w, "try again", status)
				} else {
					fmt.Fprint(w, "original archive")
				}
			}))
			defer server.Close()
			root := t.TempDir()
			pkg := testArchive(server.URL+"/a.deb", "a.deb", "original archive")
			runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, []archive{pkg})...), 0)
			if attempts.Load() != 2 {
				t.Fatalf("requests = %d, want a failed attempt and one retry", attempts.Load())
			}
			assertFile(t, filepath.Join(root, "out/debs", "0-"+pkg.SHA256+".deb"), "original archive")
		})
	}
}

func TestPrepareDownloadsInParallel(t *testing.T) {
	var started, active, maximum atomic.Int32
	ready := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			fmt.Fprint(w, "the PGDG key")
			return
		}
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old && !maximum.CompareAndSwap(old, n); old = maximum.Load() {
		}
		if started.Add(1) == 4 {
			close(ready)
		}
		select {
		case <-ready:
			fmt.Fprint(w, "original archive")
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	root := t.TempDir()
	var packages []archive
	var manifest strings.Builder
	for index, filename := range []string{"e.deb", "d.deb", "c.deb", "b.deb", "a.deb"} {
		packages = append(packages, testArchive(server.URL+"/"+filename, filename, "original archive"))
		fmt.Fprintf(&manifest, "%s  debs/%d-%s.deb\n", checksum("original archive"), index, checksum("original archive"))
	}
	runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, packages)...), 0)
	if maximum.Load() != 4 {
		t.Fatalf("maximum concurrent downloads = %d, want four", maximum.Load())
	}
	assertFile(t, filepath.Join(root, "out/manifest.sha256"), manifest.String())
}

func TestStageInputsRejectsStaleFiles(t *testing.T) {
	for _, mode := range []string{"prepare", "stage"} {
		for _, filename := range []string{"stale.deb", "a_1%3a1_amd64.deb"} {
			t.Run(mode+"/"+filename, func(t *testing.T) {
				root := t.TempDir()
				writeTestFile(t, filepath.Join(root, "out/debs", filename), "unverified archive")
				pkg := testArchive("https://example.invalid/a.deb", "a_1%3a1_amd64.deb", "original archive")
				err := stageInputs(mode, packageLock{Architecture: "amd64", Packages: []archive{pkg}}, keyPin{}, "", "", filepath.Join(root, "out"))
				if err == nil {
					t.Fatal("stageInputs accepted stale files")
				}
			})
		}
	}
}

func TestDownloadDeadline(t *testing.T) {
	t.Run("canceled during retryable request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			cancel()
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		err := download(ctx, server.Client(), []string{server.URL}, filepath.Join(t.TempDir(), "a.deb"), checksum("archive"), 7, make([]byte, 32*1024))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("download error = %v, want cancellation", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("requests = %d, want cancellation after the first request to prevent retries", attempts.Load())
		}
	})
	t.Run("expired before request", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
		defer cancel()
		err := download(ctx, server.Client(), []string{server.URL}, filepath.Join(t.TempDir(), "a.deb"), checksum("archive"), 7, make([]byte, 32*1024))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("download error = %v, want deadline exceeded", err)
		}
		if attempts.Load() != 0 {
			t.Fatalf("requests = %d, want an expired deadline to prevent all requests", attempts.Load())
		}
	})
}

func TestPrepareRetriesTransportError(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			fmt.Fprint(w, "the PGDG key")
		} else if attempts.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		} else {
			fmt.Fprint(w, "original archive")
		}
	}))
	defer server.Close()
	root := t.TempDir()
	pkg := testArchive(server.URL+"/a.deb", "a.deb", "original archive")
	runTestCommand(t, append([]string{"prepare"}, testInputs(t, root, server.URL, []archive{pkg})...), 0)
	if attempts.Load() != 2 {
		t.Fatalf("requests = %d, want a failed attempt and one retry", attempts.Load())
	}
	assertFile(t, filepath.Join(root, "out/debs", "0-"+pkg.SHA256+".deb"), "original archive")
}
