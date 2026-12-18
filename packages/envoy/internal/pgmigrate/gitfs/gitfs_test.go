package gitfs

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

const fileCount = 20

func TestReadFetchesTheBlobsAPartialCloneLacksInOneFetch(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	before := fetches(t, clone)

	files, err := Read(clone, base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	assertBaseFiles(t, files)
	if got := fetches(t, clone) - before; got != 1 {
		t.Fatalf("Read made %d fetches for the %d blobs the clone lacked, want 1", got, fileCount)
	}

	files, err = Read(src, base, "migrations")
	if err != nil {
		t.Fatalf("read a repository that is no partial clone: %v", err)
	}
	assertBaseFiles(t, files)
}

// git's own fetch of a missing object tries each remote whose promisor setting is true, as git
// reads a boolean, in the order of the configuration, and extensions.partialClone's remote last.
func TestReadFetchesFromThePromisorRemotesInTheOrderGitTriesThem(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	gitIn(t, clone, "remote", "add", "stale", "file://"+filepath.ToSlash(filepath.Join(t.TempDir(), "gone")))
	gitIn(t, clone, "config", "extensions.partialClone", "stale")
	gitIn(t, clone, "config", "remote.origin.promisor", "yes")
	before := fetches(t, clone)

	files, err := Read(clone, base, "migrations")
	if err != nil {
		t.Fatalf("Read with origin's promisor setting yes and extensions.partialClone naming a remote that is gone: %v", err)
	}
	assertBaseFiles(t, files)
	if got := fetches(t, clone) - before; got != 1 {
		t.Fatalf("Read made %d fetches, want 1, from origin", got)
	}
}

func TestReadRefusesADirectoryInsideDir(t *testing.T) {
	src, _ := history(t)
	if err := os.MkdirAll(filepath.Join(src, "migrations", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "migrations", "nested", "x.sql"), []byte("select 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", "migrations")
	commit(t, src, "nested")
	head := gitIn(t, src, "rev-parse", "HEAD")

	if _, err := Read(src, head, "migrations"); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatalf("Read of a directory holding a directory: err = %v, want an error naming nested", err)
	}
}

// history makes a repository that serves partial clones and whose base commit holds fileCount
// files under migrations/, each rewritten by the commit after it, so a clone checked out at
// neither holds none of the base's blobs. It answers the repository and the base.
func history(t *testing.T) (string, string) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	src := filepath.Join(t.TempDir(), "src")
	gitIn(t, filepath.Dir(src), "init", "-q", src)
	gitIn(t, src, "config", "uploadpack.allowFilter", "true")
	gitIn(t, src, "config", "uploadpack.allowAnySHA1InWant", "true")
	if err := os.Mkdir(filepath.Join(src, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(prefix string) {
		for i := range fileCount {
			name := filepath.Join(src, "migrations", fmt.Sprintf("%02d.up.sql", i))
			if err := os.WriteFile(name, []byte(fmt.Sprintf("%s %d\n", prefix, i)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		gitIn(t, src, "add", "migrations")
	}
	write("base")
	commit(t, src, "base")
	base := gitIn(t, src, "rev-parse", "HEAD")
	write("head")
	commit(t, src, "head")
	return src, base
}

func assertBaseFiles(t *testing.T, files fstest.MapFS) {
	t.Helper()
	if len(files) != fileCount {
		t.Fatalf("Read answered %d files, want %d", len(files), fileCount)
	}
	for i := range fileCount {
		name := fmt.Sprintf("migrations/%02d.up.sql", i)
		file, ok := files[name]
		if !ok {
			t.Fatalf("Read answered no %s", name)
		}
		if want := fmt.Sprintf("base %d\n", i); string(file.Data) != want {
			t.Fatalf("%s = %q, want %q", name, file.Data, want)
		}
	}
}

// partialClone clones src over file:// with no blobs and no checkout, so the clone lacks every
// blob of src, as CI's checkout lacks every blob of an older commit.
func partialClone(t *testing.T, src string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	gitIn(t, filepath.Dir(clone), "clone", "-q", "--filter=blob:none", "--no-checkout", "file://"+filepath.ToSlash(src), clone)
	return clone
}

// fetches counts the fetches the repository made from its promisor remote: git keeps the pack
// of each such fetch with a .promisor file beside it, the clone's own fetch among them.
func fetches(t *testing.T, repository string) int {
	t.Helper()
	promisors, err := filepath.Glob(filepath.Join(repository, ".git", "objects", "pack", "*.promisor"))
	if err != nil {
		t.Fatal(err)
	}
	return len(promisors)
}

func commit(t *testing.T, repository, message string) {
	t.Helper()
	gitIn(t, repository, "-c", "user.name=gitfs", "-c", "user.email=gitfs@example.test", "commit", "-q", "-m", message)
}

// gitIn runs git with args in dir and answers its standard output, trimmed.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.Bytes())
	}
	return strings.TrimSpace(string(out))
}
