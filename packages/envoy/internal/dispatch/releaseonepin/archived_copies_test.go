package releaseonepin

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func archivedBase(t *testing.T) string {
	t.Helper()
	const archiveName = "legion_release_one_base_42f3fd73"
	const helper = "packages/envoy-client/test/base-release-reader.ts"
	helperCommit := regexp.MustCompile(`(?m)^export const BASE_RELEASE_COMMIT = "([0-9a-f]{40})";`).FindSubmatch(readRepositoryFile(t, helper))
	if len(helperCommit) != 2 || string(helperCommit[1]) != PayloadReaderCommit {
		t.Fatalf("%s must name %s as BASE_RELEASE_COMMIT", helper, PayloadReaderCommit)
	}
	declarations := readRepositoryFile(t, "bazel/archives.MODULE.bazel")
	var archive []byte
	for _, block := range bytes.Split(declarations, []byte("\nhttp_archive(")) {
		if bytes.Contains(block, []byte(`name = "`+archiveName+`"`)) {
			archive = block
			break
		}
	}
	if !bytes.Contains(archive, []byte(`strip_prefix = "legion-`+PayloadReaderCommit+`"`)) ||
		!bytes.Contains(archive, []byte(`"https://github.com/cybermonklabs/legion/archive/`+PayloadReaderCommit+`.tar.gz"`)) {
		t.Fatalf("%s in bazel/archives.MODULE.bazel must fetch %s", archiveName, PayloadReaderCommit)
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

func requireArchivedReaders(t *testing.T, base string) {
	t.Helper()
	const digestFile = "testdata/archived-readers-sha256.txt"
	pinned := readLocalFile(t, digestFile)
	if !bytes.Contains(pinned, []byte("git archive "+PayloadReaderCommit+" ")) {
		t.Fatalf("%s must hold the digest that its command gives for %s", digestFile, PayloadReaderCommit)
	}
	var paths []string
	if err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			paths = append(paths, filepath.ToSlash(name))
		} else if filepath.ToSlash(name) == "packages/envoy" {
			return filepath.SkipDir
		}
		return nil
	}); err != nil {
		t.Fatalf("list the archived readers: %v", err)
	}
	slices.Sort(paths)
	digest := sha256.New()
	for _, path := range paths {
		fmt.Fprintf(digest, "%x  %s\n", sha256.Sum256(readBaseFile(t, base, path)), path)
	}
	if got := digest.Sum(nil); !bytes.HasSuffix(pinned, fmt.Appendf(nil, "\n%x\n", got)) {
		t.Fatalf("the %d archived reader files and manifests (digest %x) are not the files of %s in %s", len(paths), got, PayloadReaderCommit, digestFile)
	}
}
