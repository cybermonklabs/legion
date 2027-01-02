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

func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }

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

func git(o *mergewindowtest.Origin, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = o.Environment()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestAnOriginImportsEveryFixtureRef(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			o := mergewindowtest.NewOriginFormat(t, format)
			base := o.SHA("main")
			commits := []mergewindowtest.ImportedCommit{
				{Parent: base, Message: "first side", Files: map[string]string{"a.txt": "a\n"}},
				{Parent: base, Message: "second side", Files: map[string]string{"b.txt": "b\n"}},
				{Parent: "#0", Message: "first side continued", Files: map[string]string{"c.txt": "c\n"}},
			}
			heads := o.ImportOnOrigin(t, commits...)
			if len(heads) != len(commits) {
				t.Fatalf("imported %d commits, want %d", len(heads), len(commits))
			}
			work := o.Clone(t)
			parents := []string{base, base, heads[0]}
			for i, head := range heads {
				ref := "refs/fixture/" + head
				if got := o.Git(t, work, "rev-parse", "--verify", ref+"^{commit}"); got != head {
					t.Fatalf("fetched fixture ref %s resolves to %s", ref, got)
				}
				if got := o.Git(t, work, "show", "-s", "--format=%P%n%s", head); got != parents[i]+"\n"+commits[i].Message {
					t.Fatalf("commit %s: got %q, want parent %s and message %q", head, got, parents[i], commits[i].Message)
				}
				for path, contents := range commits[i].Files {
					if got := o.Git(t, work, "show", head+":"+path); got != strings.TrimSpace(contents) {
						t.Fatalf("commit %s file %s: got %q, want %q", head, path, got, contents)
					}
				}
			}
			if got := o.Git(t, o.Repository(), "for-each-ref", "--format=%(refname)", "refs/imported"); got != "" {
				t.Fatalf("temporary import ref remains: %s", got)
			}
			t.Logf("verified %d imported commits and their fetched fixture refs (%s)", len(heads), format)
		})
	}
}
