package testimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// These tests run one at a time: each sets the variables Load reads (t.Setenv). Each writes an
// archive of its own, since Load keeps each load for the test binary by archive and repository.
// The archives are synthetic OCI image layouts of one image, and the loader a stand-in that takes
// only the exact command line Load must run, prints the reference it loaded, and records each run.

const archiveEnv = "TESTIMAGE_TEST_ARCHIVE"

// writeArchive writes an OCI image layout tar of one synthetic image at path and returns its
// config digest.
func writeArchive(t *testing.T, path string) string {
	t.Helper()
	digest := func(body []byte) string {
		sum := sha256.Sum256(body)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	encode := func(value any) []byte {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	layer := []byte("synthetic layer of " + path + "\n")
	config := encode(map[string]any{
		"architecture": "amd64", "os": "linux",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{digest([]byte("synthetic uncompressed layer"))}},
	})
	manifest := encode(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": digest(config), "size": len(config)},
		"layers":        []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": digest(layer), "size": len(layer)}},
	})
	index := encode(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []any{map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": digest(manifest), "size": len(manifest)}},
	})
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, entry := range []struct {
		name string
		body []byte
	}{
		{"blobs/sha256/" + strings.TrimPrefix(digest(config), "sha256:"), config},
		{"blobs/sha256/" + strings.TrimPrefix(digest(layer), "sha256:"), layer},
		{"blobs/sha256/" + strings.TrimPrefix(digest(manifest), "sha256:"), manifest},
		{"index.json", index},
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
	} {
		if err := writer.WriteHeader(&tar.Header{Name: entry.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(entry.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, archive.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return digest(config)
}

// writeLoader writes the stand-in loader at path. It appends each run's arguments to calls, takes
// only the archive and one of references, and then prints that reference; with failure set it
// instead writes failure to stderr and exits 1.
func writeLoader(t *testing.T, path, calls, archive string, references []string, failure string) {
	t.Helper()
	var accepted []string
	for _, reference := range references {
		accepted = append(accepted, `[ "$2" = `+shellWord(reference)+` ]`)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> " + shellWord(calls) + "\n" +
		`[ "$#" = 2 ] && [ "$1" = ` + shellWord(archive) + ` ] && { ` + strings.Join(accepted, " || ") + `; } || exit 89` + "\n"
	if failure != "" {
		script += "printf '%s\\n' " + shellWord(failure) + " >&2\nexit 1\n"
	} else {
		script += "printf '%s\\n' \"$2\"\n"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// runs is how many times the stand-in loader ran.
func runs(t *testing.T, calls string) int {
	t.Helper()
	data, err := os.ReadFile(calls)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// stoppingTB is a testing.TB whose Fatal, Fatalf and FailNow record why and stop the goroutine that
// calls them (runtime.Goexit), as a test's own do, without failing the test it wraps.
type stoppingTB struct {
	testing.TB
	mu      sync.Mutex
	stopped string
}

func (s *stoppingTB) Fatalf(format string, args ...any) {
	s.mu.Lock()
	s.stopped = fmt.Sprintf(format, args...)
	s.mu.Unlock()
	runtime.Goexit()
}

func (s *stoppingTB) Fatal(args ...any) { s.Fatalf("%s", fmt.Sprint(args...)) }

func (s *stoppingTB) FailNow() { s.Fatalf("FailNow") }

func (s *stoppingTB) stop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// callLoad runs Load on a goroutine of its own with a TB that stops rather than fails, and returns
// the reference Load returned and why it stopped the test, "" when it did not.
func callLoad(t *testing.T, repository string) (reference, stopped string) {
	t.Helper()
	tb := &stoppingTB{TB: t}
	done := make(chan string, 1)
	go func() {
		returned := ""
		defer func() { done <- returned }()
		returned = Load(tb, archiveEnv, repository)
	}()
	reference = testwait.Receive(t, "Load to return or to stop the test", done)
	return reference, tb.stop()
}

// unset removes name from the environment until the test ends.
func unset(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

// An unset archive variable or loader variable fails the test naming it, and runs no loader.
func TestLoadFailsNamingAnUnsetVariable(t *testing.T) {
	for _, name := range []string{archiveEnv, LoaderEnv} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			archive, loader, calls := filepath.Join(dir, "image.oci.tar"), filepath.Join(dir, "loader"), filepath.Join(dir, "calls")
			config := writeArchive(t, archive)
			writeLoader(t, loader, calls, archive, []string{"legion-test:" + strings.TrimPrefix(config, "sha256:")[:12]}, "")
			t.Setenv(archiveEnv, archive)
			t.Setenv(LoaderEnv, loader)
			unset(t, name)
			reference, stopped := callLoad(t, "legion-test")
			if reference != "" || !strings.Contains(stopped, name+" is unset") {
				t.Fatalf("Load = %q, stopped %q; want a stop that names %s unset", reference, stopped, name)
			}
			if n := runs(t, calls); n != 0 {
				t.Fatalf("the loader ran %d times", n)
			}
		})
	}
}

// A variable that names a path where no file is, or a directory, fails the test naming it, and
// runs no loader.
func TestLoadFailsNamingAVariableThatNamesNoFile(t *testing.T) {
	for _, name := range []string{archiveEnv, LoaderEnv} {
		for _, target := range []string{"missing", "directory"} {
			t.Run(name+"/"+target, func(t *testing.T) {
				dir := t.TempDir()
				archive, loader, calls := filepath.Join(dir, "image.oci.tar"), filepath.Join(dir, "loader"), filepath.Join(dir, "calls")
				config := writeArchive(t, archive)
				writeLoader(t, loader, calls, archive, []string{"legion-test:" + strings.TrimPrefix(config, "sha256:")[:12]}, "")
				if err := os.Mkdir(filepath.Join(dir, "directory"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv(archiveEnv, archive)
				t.Setenv(LoaderEnv, loader)
				t.Setenv(name, filepath.Join(dir, target))
				reference, stopped := callLoad(t, "legion-test")
				if reference != "" || !strings.Contains(stopped, name+" names "+filepath.Join(dir, target)+", which is no file") {
					t.Fatalf("Load = %q, stopped %q; want a stop that names %s", reference, stopped, name)
				}
				if n := runs(t, calls); n != 0 {
					t.Fatalf("the loader ran %d times", n)
				}
			})
		}
	}
}

// Load reads both variables as runfiles paths from the workspace root, runs the loader once for
// two calls with one archive and repository and once more for another repository, and returns
// <repository>:<the first 12 hex of the archive's config digest>.
func TestLoadRunsTheLoaderOncePerRepositoryAndReturnsTheConfigDigestTag(t *testing.T) {
	dir := t.TempDir()
	runfiles := filepath.Join(dir, "runfiles")
	const archivePath = "packages/envoy/smoke-image.oci.tar"
	const loaderPath = "tools/oci/cmd/load-oci-archive/load-oci-archive_/load-oci-archive"
	archive, calls := filepath.Join(runfiles, "_main", archivePath), filepath.Join(dir, "calls")
	tag := strings.TrimPrefix(writeArchive(t, archive), "sha256:")[:12]
	smoke, heldPort := "legion-envoy-smoke:"+tag, "legion-envoy-held-port:"+tag
	writeLoader(t, filepath.Join(runfiles, "_main", loaderPath), calls, archive, []string{smoke, heldPort}, "")
	t.Setenv("TEST_SRCDIR", runfiles)
	t.Setenv("TEST_WORKSPACE", "_main")
	t.Setenv(archiveEnv, archivePath)
	t.Setenv(LoaderEnv, loaderPath)
	for _, want := range []struct {
		repository, reference string
		runs                  int
	}{
		{"legion-envoy-smoke", smoke, 1},
		{"legion-envoy-smoke", smoke, 1},
		{"legion-envoy-held-port", heldPort, 2},
	} {
		reference, stopped := callLoad(t, want.repository)
		if stopped != "" || reference != want.reference {
			t.Fatalf("Load(%s) = %q, stopped %q; want %s", want.repository, reference, stopped, want.reference)
		}
		if n := runs(t, calls); n != want.runs {
			t.Fatalf("after Load(%s) the loader has run %d times; want %d", want.repository, n, want.runs)
		}
	}
}

// A load that failed fails each later call for the same archive and repository with the same
// failure, the loader's own account included, and the loader does not run again.
func TestAFailedLoadFailsEachLaterCallAlikeWithoutRunningTheLoaderAgain(t *testing.T) {
	dir := t.TempDir()
	archive, loader, calls := filepath.Join(dir, "image.oci.tar"), filepath.Join(dir, "loader"), filepath.Join(dir, "calls")
	config := writeArchive(t, archive)
	const failure = "load-oci-archive: synthetic failure of the copy"
	writeLoader(t, loader, calls, archive, []string{"legion-test:" + strings.TrimPrefix(config, "sha256:")[:12]}, failure)
	t.Setenv(archiveEnv, archive)
	t.Setenv(LoaderEnv, loader)
	_, first := callLoad(t, "legion-test")
	_, second := callLoad(t, "legion-test")
	if !strings.Contains(first, failure) || second != first {
		t.Fatalf("the two calls stopped with %q and %q; want the same stop with the loader's %q", first, second, failure)
	}
	if n := runs(t, calls); n != 1 {
		t.Fatalf("the loader ran %d times; want once", n)
	}
}
