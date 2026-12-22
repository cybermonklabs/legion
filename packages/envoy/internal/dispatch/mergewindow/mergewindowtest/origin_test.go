package mergewindowtest_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestMain runs the tests through Main.
func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }

// Each origin is a test's own copy of the binary's one origin: what one origin's test pushes,
// serves or moves aside reaches no other origin, made before the change or after it, and the copy
// keeps the configuration origin.sh gives the repository. Neither the origin's repository nor a
// clone holds a description file, which only git's template directory writes: the fixture's git
// reads no template directory, a host path outside the inputs a test target declares.
func TestEachOriginIsItsTestsOwnCopy(t *testing.T) {
	t.Parallel()
	a, b := mergewindowtest.NewOrigin(t), mergewindowtest.NewOrigin(t)
	work := a.Clone(t)
	pushed := a.Commit(t, work, a.SHA("main"), "a commit of a's own", map[string]string{"own.txt": "a\n"})
	c := mergewindowtest.NewOrigin(t)

	for _, clone := range []struct {
		name   string
		origin *mergewindowtest.Origin
		want   bool
	}{{"a second clone of a", a, true}, {"a clone of b", b, false}, {"a clone of c, made after a's push", c, false}} {
		dir := clone.origin.Clone(t)
		_, err := git(clone.origin, dir, "cat-file", "-e", pushed+"^{commit}")
		if got := err == nil; got != clone.want {
			t.Errorf("%s holds a's pushed commit %s: %t, want %t (%v)", clone.name, pushed, got, clone.want, err)
		}
	}

	scratch := t.TempDir()
	a.Serve(t, "o/s")
	if out, err := git(a, scratch, "ls-remote", a.URL()+"/o/s.git"); err != nil {
		t.Errorf("a's server does not answer o/s after a.Serve: %v\n%s", err, out)
	}
	if out, err := git(b, scratch, "ls-remote", b.URL()+"/o/s.git"); err == nil {
		t.Errorf("b's server answers o/s, which only a serves:\n%s", out)
	}

	repository := a.Repository()
	for key, want := range map[string]string{
		"uploadpack.allowFilter": "true", "uploadpack.allowAnySHA1InWant": "true", "gc.auto": "0", "maintenance.auto": "false",
	} {
		if got, err := git(a, scratch, "config", "--file", filepath.Join(repository, "config"), "--get", key); err != nil || got != want {
			t.Errorf("a's repository's %s = %q (%v), want %q as origin.sh sets it", key, got, err, want)
		}
	}

	for made, path := range map[string]string{
		"testdata/origin.sh's git init":               filepath.Join(repository, "description"),
		"the binary's git clone (which Clone copies)": filepath.Join(work, ".git", "description"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s copied a template directory: it wrote %s (stat error %v)", made, path, err)
		}
	}

	a.MoveAway(t)
	if out, err := git(a, work, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*"); err == nil {
		t.Errorf("a fetch from a's repository moved away succeeded:\n%s", out)
	}
	b.Clone(t)
}

// git runs git in dir, a directory of the test's, under o's whole environment, and answers its
// trimmed output and its error: a refusal is an answer here, where Origin.Git fails the test.
func git(o *mergewindowtest.Origin, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = o.Environment()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
