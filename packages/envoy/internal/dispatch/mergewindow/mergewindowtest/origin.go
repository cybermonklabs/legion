// Package mergewindowtest holds the merge window's real-git fixtures.
package mergewindowtest

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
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

// NewOrigin builds the fixture shared with the script-verdict generator. testdata/origin.sh
// clears every GIT_ variable it inherits and gives each git it runs no global or system
// configuration, so the caller's git settings reach none of it.
func NewOrigin(t testing.TB) *Origin {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("bash", filepath.Join(sourceDirectory(t), "..", "testdata", "origin.sh"), root)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build conflict origin: %v\n%s", err, out)
	}
	o := &Origin{root: root, home: t.TempDir(), shas: make(map[string]string)}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && len(fields[1]) == 40 {
			o.shas[fields[0]] = fields[1]
		}
	}
	if len(o.shas) != 33 {
		t.Fatalf("origin returned %d named commits, want 33: %s", len(o.shas), out)
	}
	return o
}

// sourceDirectory is this package's own directory, found from this file's own path rather than
// from the process's working directory, so the test of every package that builds the fixture runs
// the one testdata/origin.sh. A test binary built without -trimpath names the file by its absolute
// path. Under Bazel it names the file from the workspace root, and testcheckout.Runfile gives its
// path in the test's runfiles tree. One built with -trimpath, as the models runner builds each Go
// check (tests/models/README.md, "Run checks"), names it by its module's path, which is the test
// binary's main module, then its path in that module. That path is found under the module's root:
// the nearest directory at or above the test's working directory that holds go.mod, since go test
// runs a test binary in its package's source directory (go help testflag).
func sourceDirectory(t testing.TB) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("this test binary carries no path for origin.go")
	}
	source = testcheckout.Runfile(source)
	if filepath.IsAbs(source) {
		return filepath.Dir(source)
	}
	var module string
	if info, ok := debug.ReadBuildInfo(); ok {
		module = info.Main.Path
	}
	inModule, ok := strings.CutPrefix(source, module+"/")
	if module == "" || !ok {
		t.Fatalf("this test binary names origin.go %s, which is no path in its main module %q", source, module)
	}
	working, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	for directory := working; ; {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return filepath.Join(directory, filepath.Dir(filepath.FromSlash(inModule)))
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("find the root of module %s, which holds origin.go: %v", module, err)
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no directory at or above %s holds go.mod, so origin.go, %s in module %s, is under no module root", working, inModule, module)
		}
		directory = parent
	}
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

// Clone gives the test a worktree with every named fixture commit.
func (o *Origin) Clone(t testing.TB) string {
	t.Helper()
	parent := t.TempDir()
	work := filepath.Join(parent, "work")
	o.Git(t, parent, "clone", "--quiet", "--no-checkout", o.URL()+"/o/r.git", work)
	o.Git(t, work, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
	return work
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
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(o.Environment(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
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
