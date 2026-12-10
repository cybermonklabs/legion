// Package mergewindowtest holds the merge window's real-git fixtures.
//
// A package whose tests make origins (NewOrigin, NewHarness) runs them through Main (or Run),
// which builds testdata/origin.sh's origin once for the test binary, so each test copies it
// rather than running the script again:
//
//	func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
package mergewindowtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// Origin is the script's commit graph, served with partial-clone support, and the environment
// of the git commands the fixture runs on it.
type Origin struct {
	root, home string
	shas       map[string]string
}

// NewOrigin gives the test an origin of its own: the fixture shared with the script-verdict
// generator, testdata/origin.sh's commit graph. Where Run built the test binary's origin, it
// copies that origin's server tree byte for byte into a directory of the test's and shares its
// named commits; where none was built, it runs the script into that directory. testdata/origin.sh
// clears every GIT_ variable it inherits and gives each git it runs no global or system
// configuration, so the caller's git settings reach none of it.
func NewOrigin(t testing.TB) *Origin {
	t.Helper()
	o := &Origin{root: t.TempDir(), home: t.TempDir()}
	if template == nil {
		shas, err := buildOrigin(o.root)
		if err != nil {
			t.Fatal(err)
		}
		o.shas = shas
		return o
	}
	// The template's server holds no symbolic link: Serve makes each one, in the test's copy.
	if err := os.CopyFS(filepath.Join(o.root, "server"), os.DirFS(filepath.Join(template.dir, "server"))); err != nil {
		t.Fatalf("copy the template origin: %v", err)
	}
	o.shas = template.shas
	return o
}

// originScript is testdata/origin.sh's path, found from this file's own, as a test's runfiles
// hold it under Bazel (testcheckout.Runfile). It answers an error rather than failing a test,
// since Run calls it before any test runs.
func originScript() (string, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("find testdata/origin.sh: the Go runtime names no source file of this package")
	}
	return filepath.Join(filepath.Dir(testcheckout.Runfile(source)), "..", "testdata", "origin.sh"), nil
}

// buildOrigin runs testdata/origin.sh into dir, an empty directory it also runs in, and answers
// the 33 commits the script names, by name. Its error carries the script's output.
func buildOrigin(dir string) (map[string]string, error) {
	script, err := originScript()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("bash", script, dir)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("build conflict origin: %v\n%s", err, out)
	}
	shas := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && len(fields[1]) == 40 {
			shas[fields[0]] = fields[1]
		}
	}
	if len(shas) != 33 {
		return nil, fmt.Errorf("origin returned %d named commits, want 33: %s", len(shas), out)
	}
	return shas, nil
}

// SHA is the commit testdata/origin.sh named name; it panics on a name the fixture lacks.
func (o *Origin) SHA(name string) string {
	sha, ok := o.shas[name]
	if !ok {
		panic("unknown origin commit: " + name)
	}
	return sha
}

// URL is the origin server root: repo o/r is URL()+"/o/r.git".
func (o *Origin) URL() string { return "file://" + filepath.Join(o.root, "server") }

// Serve makes the origin server answer repo, an owner/name of owner o, with o/r's repository, so
// a window of a second repository can ask the conflict worker about o/r's commits.
func (o *Origin) Serve(t testing.TB, repo string) {
	t.Helper()
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner != "o" {
		t.Fatalf("Serve(%q): want a repository of owner o", repo)
	}
	if err := os.Symlink(o.repository(), filepath.Join(o.root, "server", "o", name+".git")); err != nil {
		t.Fatalf("Serve(%q): %v", repo, err)
	}
}

// Clone gives the test a worktree with every named fixture commit and every commit Push put on
// the origin before the call. Where Run built the test binary's origin, it copies the template's
// clone into a directory of the test's, points the copy's origin remote at this origin and
// fetches its fixture refs (fetchFixtures), which brings what the test pushed; where none was
// built, it clones the origin.
func (o *Origin) Clone(t testing.TB) string {
	t.Helper()
	parent := t.TempDir()
	work := filepath.Join(parent, "work")
	if template == nil {
		if err := o.clone(t.Context(), parent, work); err != nil {
			t.Fatal(err)
		}
		return work
	}
	if err := os.CopyFS(work, os.DirFS(filepath.Join(template.dir, "work"))); err != nil {
		t.Fatalf("copy the template clone: %v", err)
	}
	o.Git(t, work, "config", "remote.origin.url", o.URL()+"/o/r.git")
	if err := o.fetchFixtures(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	return work
}

// clone clones o/r of the origin into work, running in parent, with no worktree checked out,
// then fetches every fixture ref into it (fetchFixtures).
func (o *Origin) clone(ctx context.Context, parent, work string) error {
	if err := o.try(ctx, parent, "clone", "--quiet", "--no-checkout", o.URL()+"/o/r.git", work); err != nil {
		return err
	}
	return o.fetchFixtures(ctx, work)
}

// fetchFixtures fetches into work, a clone of o/r, every ref under refs/fixture/ of its origin,
// where origin.sh and Push put each commit and which a clone's default refspec leaves out.
func (o *Origin) fetchFixtures(ctx context.Context, work string) error {
	return o.try(ctx, work, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
}

// Environment is the whole environment of the fixture's git commands: a HOME of the test's own,
// no system or global configuration, no prompt, and the fixture's file origin allowed.
// No variable of the test process reaches them. The git that runs is the one on the test process's
// PATH, and it finds its own helpers through its exec path.
//
// Automatic maintenance is off for these commands because detached Git maintenance can keep
// mutating fixture repositories after a command returns and invalidate repository snapshot
// assertions. testdata/origin.sh sets the same keys on the bare origin for receive-pack.
func (o *Origin) Environment() []string {
	return []string{"HOME=" + o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
		"GIT_CONFIG_KEY_2=maintenance.auto", "GIT_CONFIG_VALUE_2=false"}
}

// Git runs git in dir with the fixture's environment and returns its trimmed output.
func (o *Origin) Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	return o.GitWithEnv(t, dir, nil, args...)
}

// GitWithEnv is Git with env added to the fixture's environment.
func (o *Origin) GitWithEnv(t testing.TB, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := o.command(t.Context(), dir, env, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// try is Git answering the command's error, with its output, rather than failing a test, for a
// caller with no test (Run) or one that fails it itself.
func (o *Origin) try(ctx context.Context, dir string, args ...string) error {
	if out, err := o.command(ctx, dir, nil, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return nil
}

// command is the git command GitWithEnv and try run: git with the fixture's committer, in dir,
// under the fixture's environment with env added.
func (o *Origin) command(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(o.Environment(), env...)
	return cmd
}

// Commit commits files, each slash-separated path with its content, on parent in work, a
// worktree Clone made, pushes the commit to the origin and returns its SHA.
func (o *Origin) Commit(t testing.TB, work, parent, message string, files map[string]string) string {
	t.Helper()
	o.Git(t, work, "checkout", "--quiet", "--detach", parent)
	for name, content := range files {
		path := filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o.Git(t, work, "add", "-A")
	o.Git(t, work, "commit", "--quiet", "-m", message)
	sha := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, sha)
	return sha
}

// Push pushes each of shas from work to the origin under refs/fixture/<sha>, which the worker
// fetches by its SHA.
func (o *Origin) Push(t testing.TB, work string, shas ...string) {
	t.Helper()
	args := []string{"push", "--quiet", "origin"}
	for _, sha := range shas {
		args = append(args, sha+":refs/fixture/"+sha)
	}
	o.Git(t, work, args...)
}

// MoveAway moves the origin's repository aside, so every fetch from it fails until MoveBack.
func (o *Origin) MoveAway(t testing.TB) {
	t.Helper()
	if err := os.Rename(o.repository(), o.repository()+".away"); err != nil {
		t.Fatal(err)
	}
}

// MoveBack puts back the repository MoveAway moved aside.
func (o *Origin) MoveBack(t testing.TB) {
	t.Helper()
	if err := os.Rename(o.repository()+".away", o.repository()); err != nil {
		t.Fatal(err)
	}
}

// repository is repo o/r's directory under URL.
func (o *Origin) repository() string { return filepath.Join(o.root, "server", "o", "r.git") }
