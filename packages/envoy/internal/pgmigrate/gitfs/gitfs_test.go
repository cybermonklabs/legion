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

// git fetches a missing object from a remote that has a partial clone filter and no promisor
// setting of its own, as it does from one whose promisor setting is true.
func TestReadFetchesFromARemoteWithOnlyAPartialCloneFilter(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	gitIn(t, clone, "config", "--unset", "remote.origin.promisor")
	if got := gitIn(t, clone, "config", "remote.origin.partialclonefilter"); got != "blob:none" {
		t.Fatalf("remote.origin.partialclonefilter = %q, want blob:none", got)
	}
	before := fetches(t, clone)

	files, err := Read(clone, base, "migrations")
	if err != nil {
		t.Fatalf("Read with origin's partial clone filter and no promisor setting: %v", err)
	}
	assertBaseFiles(t, files)
	if got := fetches(t, clone) - before; got != 1 {
		t.Fatalf("Read made %d fetches, want 1", got)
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

// Names lists the names of a directory a commit holds from its tree alone: in a partial clone that
// lacks every blob, it lists the base's fileCount names and fetches nothing. A directory the commit
// does not hold is no error, and says so; a commit the repository cannot read is an error, so it
// never reads as a commit that holds an empty directory.
func TestNamesListsADirectoryWithoutFetchingABlob(t *testing.T) {
	src, base := history(t)
	clone := partialClone(t, src)
	before := fetches(t, clone)

	names, held, err := Names(clone, base, "migrations")
	if err != nil || !held {
		t.Fatalf("Names of migrations at the base: held %t, err %v; want it held", held, err)
	}
	if len(names) != fileCount {
		t.Fatalf("Names answered %q, want %d names", names, fileCount)
	}
	for i, name := range names {
		if want := fmt.Sprintf("%02d.up.sql", i); name != want {
			t.Errorf("name %d = %q, want %q", i, name, want)
		}
	}
	if got := fetches(t, clone) - before; got != 0 {
		t.Errorf("Names made %d fetches, want none", got)
	}

	if names, held, err := Names(clone, base, "elsewhere"); err != nil || held || names != nil {
		t.Errorf("Names of a directory the base lacks: %q, held %t, err %v; want none, not held, no error", names, held, err)
	}
	missing := strings.Repeat("0", 40)
	if _, held, err := Names(clone, missing, "migrations"); err == nil || held {
		t.Errorf("Names at a commit the repository lacks: held %t, err %v; want an error", held, err)
	}
}

// Names tells a directory a commit lacks from one it cannot read: a tree on the way to dir that
// the repository lacks, as a partial clone whose fetch of it failed lacks it, is an error, never a
// directory the commit does not hold, which would read as an empty set and pass every check of it.
// The controls: the same directory reads while the tree is there, a name that dir only begins with
// is no directory of it, and a file at dir is an error rather than a set.
func TestNamesRefusesATreeOnTheWayItCannotRead(t *testing.T) {
	src, _ := history(t)
	if err := os.MkdirAll(filepath.Join(src, "store", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "store", "migrations", "00.up.sql"), []byte("select 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "plain"), []byte("a file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", "store", "plain")
	commit(t, src, "nested")
	head := gitIn(t, src, "rev-parse", "HEAD")

	if names, held, err := Names(src, head, "store/migrations"); err != nil || !held || len(names) != 1 || names[0] != "00.up.sql" {
		t.Fatalf("Names of store/migrations while every tree is there: %q, held %t, err %v; want 00.up.sql, held", names, held, err)
	}
	if names, held, err := Names(src, head, "store/migration"); err != nil || held || names != nil {
		t.Errorf("Names of store/migration, which store/migrations only begins with: %q, held %t, err %v; want none, not held, no error", names, held, err)
	}
	if _, held, err := Names(src, head, "plain"); err == nil || held {
		t.Errorf("Names of plain, a file: held %t, err %v; want an error", held, err)
	}

	store := gitIn(t, src, "rev-parse", head+":store")
	if err := os.Remove(filepath.Join(src, ".git", "objects", store[:2], store[2:])); err != nil {
		t.Fatalf("remove the loose tree of store: %v", err)
	}
	if names, held, err := Names(src, head, "store/migrations"); err == nil || held {
		t.Errorf("Names of store/migrations without the tree of store: %q, held %t, err %v; want an error", names, held, err)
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
