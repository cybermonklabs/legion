package gitfs

import (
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
	assertReadsTheBaseInOneFetch(t, clone, base)
}

func TestReadReadsARepositoryThatIsNoPartialClone(t *testing.T) {
	src, base := history(t)
	files, err := Read(src, base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	assertBaseFiles(t, files)
}

// git fetches a missing object from a remote that has a partial clone filter and no promisor
// setting of its own, as it does from one whose promisor setting is true.
func TestReadFetchesFromARemoteWithOnlyAPartialCloneFilter(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	gitIn(t, clone, "config", "--unset", "remote.origin.promisor")
	if _, err := git(clone, nil, "config", "remote.origin.partialclonefilter"); err != nil {
		t.Fatalf("the clone has no partial clone filter: %v", err)
	}
	assertReadsTheBaseInOneFetch(t, clone, base)
}

// The prefetch reads no diff.orderFile of the repository's configuration, which fails a diff when
// git cannot read its file.
func TestReadReadsNoDiffOrderFile(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	gitIn(t, clone, "config", "diff.orderFile", filepath.Join(t.TempDir(), "absent"))
	assertReadsTheBaseInOneFetch(t, clone, base)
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

// Each git command Read runs fails in turn, through a git on PATH that refuses that one command and
// runs every other, and Read's error names the directory and git's reason, as Read's doc says, and
// git once: git's own error names the command.
func TestReadNamesTheDirectoryAndGitsReasonWhenAGitCommandFails(t *testing.T) {
	src, base := history(t)
	for _, command := range []string{"ls-tree", "hash-object", "diff-tree", "cat-file"} {
		t.Run(command, func(t *testing.T) {
			reason := "refused " + command
			gitOnPath(t, fmt.Sprintf("if [ \"$1\" = %s ]; then echo %q >&2; exit 1; fi", command, reason))
			_, err := Read(src, base, "migrations")
			if err == nil || !strings.Contains(err.Error(), "migrations at "+base) || !strings.Contains(err.Error(), reason) {
				t.Fatalf("Read where git %s fails: err = %v, want an error naming migrations at %s and %q", command, err, base, reason)
			}
			if got := strings.Count(err.Error(), "git "); got != 1 {
				t.Fatalf("Read where git %s fails: err = %v, which names git %d times, want once", command, err, got)
			}
		})
	}
}

// A git on PATH hands git cat-file --batch the zero object id in place of one file's blob, which
// git answers missing, and Read's error names that file.
func TestReadNamesTheFileWhoseBlobGitDoesNotAnswer(t *testing.T) {
	src, base := history(t)
	blob := gitIn(t, src, "rev-parse", base+":migrations/03.up.sql")
	gitOnPath(t, fmt.Sprintf("if [ \"$1\" = cat-file ]; then sed 's/^%s$/%s/' | \"$installed\" \"$@\"; exit; fi", blob, strings.Repeat("0", len(blob))))
	if _, err := Read(src, base, "migrations"); err == nil || !strings.Contains(err.Error(), "migrations/03.up.sql") {
		t.Fatalf("Read where git answers no blob for migrations/03.up.sql: err = %v, want an error naming it", err)
	}
}

// history makes a repository that serves partial clones and whose base commit holds fileCount
// files under migrations/, each rewritten by the commit after it, so only a read of the base
// answers the base's text. It answers the repository and the base. For the whole test, Read's git
// included, it takes every GIT_ variable out of the environment, since an inherited GIT_DIR names
// the repository git acts on whatever directory it stands in
// (docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md), and sets
// GIT_CONFIG_NOSYSTEM and GIT_CONFIG_GLOBAL, so no system or user git configuration decides what
// git does.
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

// assertReadsTheBaseInOneFetch fails the test unless Read answers the base's files from the
// partial clone, and the clone fetched them in one fetch.
func assertReadsTheBaseInOneFetch(t *testing.T, clone, base string) {
	t.Helper()
	before := fetches(t, clone)
	files, err := Read(clone, base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	assertBaseFiles(t, files)
	if got := fetches(t, clone) - before; got != 1 {
		t.Fatalf("Read made %d fetches for the %d blobs the clone lacked, want 1", got, fileCount)
	}
}

// partialClone clones src over file:// with no blobs and no checkout, so the clone lacks every
// blob of src, as CI's checkout lacks each blob of an older commit that its own commit does not
// hold.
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
	out, err := git(dir, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// gitOnPath puts first on PATH a git that runs line, a line of shell that can run the git found
// before it as "$installed", and then runs that git with its own arguments.
func gitOnPath(t *testing.T, line string) {
	t.Helper()
	installed, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ninstalled=%q\n%s\nexec \"$installed\" \"$@\"\n", installed, line)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
