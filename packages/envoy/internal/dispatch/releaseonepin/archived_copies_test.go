package releaseonepin

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func archivedBase(t *testing.T, pin string) string {
	t.Helper()
	const archiveName = "legion_release_one_base_42f3fd73"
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
	return filepath.Dir(rootRunfile)
}
