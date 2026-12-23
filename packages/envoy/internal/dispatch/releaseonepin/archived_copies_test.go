package releaseonepin

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func requireArchivedBaseCopies(t *testing.T, checkout, pin string) {
	t.Helper()
	const archiveName = "legion_release_one_base_a8f01faa"
	const helper = "packages/envoy-client/test/base-release-reader.ts"
	helperCommit := regexp.MustCompile(`(?m)^export const BASE_RELEASE_COMMIT = "([0-9a-f]{40})";`).FindSubmatch(readRepositoryFile(t, helper))
	if len(helperCommit) != 2 || string(helperCommit[1]) != pin {
		t.Fatalf("%s must name %s as BASE_RELEASE_COMMIT", helper, pin)
	}
	declarations := readRepositoryFile(t, "bazel/archives.MODULE.bazel")
	var archive []byte
	for _, block := range bytes.Split(declarations, []byte("\nhttp_archive(")) {
		if bytes.Contains(block, []byte(`name = "`+archiveName+`"`)) {
			archive = block
			break
		}
	}
	if !bytes.Contains(archive, []byte(`strip_prefix = "legion-`+pin+`"`)) ||
		!bytes.Contains(archive, []byte(`"https://github.com/cybermonklabs/legion/archive/`+pin+`.tar.gz"`)) {
		t.Fatalf("%s in bazel/archives.MODULE.bazel must fetch %s at %s", archiveName, pinName, pin)
	}
	rootRunfile := os.Getenv("RELEASE_ONE_BASE_ROOT_PACKAGE_JSON")
	if rootRunfile == "" {
		t.Fatal("RELEASE_ONE_BASE_ROOT_PACKAGE_JSON is unset: run releaseonepin_test through Bazel with its pinned archive data")
	}
	runfiles := os.Getenv("RUNFILES_DIR")
	if runfiles == "" {
		runfiles = os.Getenv("TEST_SRCDIR")
	}
	if !filepath.IsAbs(rootRunfile) {
		if runfiles == "" {
			t.Fatal("the archived base reader requires RUNFILES_DIR or TEST_SRCDIR")
		}
		rootRunfile = filepath.Join(runfiles, filepath.FromSlash(rootRunfile))
	}
	root := filepath.Dir(rootRunfile)
	paths := []string{"package.json"}
	for _, pkg := range []string{"contracts", "envoy-client", "pi-shared", "cipher-client"} {
		paths = append(paths, "packages/"+pkg+"/package.json", "packages/"+pkg+"/src")
	}
	cmd := gitCommand(filepath.Join(checkout, repositoryRoot), append([]string{"archive", "--format=tar", pin}, paths...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open the pinned reader's archive: %v", err)
	}
	if err := cmd.Start(); err != nil {
		stdout.Close()
		t.Fatalf("start the pinned reader's archive: %v", err)
	}
	defer func() {
		stdout.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("git archive of %s: %v: %s", pin, err, stderr.String())
		}
	}()
	stream := tar.NewReader(stdout)
	var buffer [32 * 1024]byte
	files := 0
	for {
		header, err := stream.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read the pinned reader's archive: %v", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		want := sha256.New()
		if _, err := io.CopyBuffer(want, stream, buffer[:]); err != nil {
			t.Fatalf("digest %s at %s: %v", header.Name, pin, err)
		}
		copied, err := os.Open(filepath.Join(root, filepath.FromSlash(header.Name)))
		if err != nil {
			t.Fatalf("read the archived copy of %s: %v", header.Name, err)
		}
		got := sha256.New()
		_, readErr := io.CopyBuffer(got, copied, buffer[:])
		closeErr := copied.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("digest the archived copy of %s: read %v; close %v", header.Name, readErr, closeErr)
		}
		if !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
			t.Errorf("the archived %s (sha256 %x) is not its file at %s (sha256 %x)", header.Name, got.Sum(nil), pin, want.Sum(nil))
		}
		files++
	}
	if files == 0 {
		t.Fatal("the pinned reader's archive held no source files")
	}
	t.Logf("checked %d archived reader source files and manifests at %s", files, pin)
}
