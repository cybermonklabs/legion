package runnerserver

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/testexec"
)

// twoUsersHelper marks the test binary that a two-user test re-executes as root, the runner's
// server, with the staging user nobody.
const twoUsersHelper = "RUNNERSERVER_TWO_USERS_HELPER"

// asRoot runs body as root, in this test binary run again under sudo, and skips the test where
// sudo cannot run a command as root without a password: the issue's pods, and the runner's
// executors, which run a staging's tests with GITHUB_ACTIONS=true.
func asRoot(t *testing.T, body func(*testing.T)) {
	t.Helper()
	if os.Getenv(twoUsersHelper) != "" {
		if os.Getuid() != 0 {
			t.Fatalf("the helper runs as user %d, not root", os.Getuid())
		}
		body(t)
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("the test needs two users on Linux")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	probe := exec.CommandContext(ctx, "sudo", "-n", "/bin/true")
	probe.Stdout, probe.Stderr = &out, &out
	if err := children.run(probe); err != nil {
		t.Skipf("the test needs sudo -n, to run as root: %v: %s", err, out.Bytes())
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	helper := exec.Command("sudo", "-n", "/usr/bin/env", "-i", "PATH="+os.Getenv("PATH"), twoUsersHelper+"=1",
		self, "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1", "-test.timeout=10m")
	helper.Stdout, helper.Stderr = &out, &out
	if err := children.run(helper); err != nil || !bytes.Contains(out.Bytes(), []byte("--- PASS: "+t.Name())) {
		t.Fatalf("the helper as root: %v\n%s", err, out.Bytes())
	}
}

// A staging's code runs as the staging user, which writes the working tree and the history lock,
// and reads the checkout's git data, the mirror and the operator's file, and cannot read the
// server's credentials or records, write the checkout's .git/config, move its .git, or write the
// runner's tools, Bazelisk's home or the install directory; and each process its code leaves ends
// with the run, whatever its environment and whatever pid file names it. The test needs two users:
// it runs itself again under sudo as root, the server, with the staging user nobody.
func TestTheStagingUserReachesOnlyWhatIsItsOwn(t *testing.T) {
	asRoot(t, twoUsers)
}

// readingBazel is the fixture's fake Bazel behind a client that reads each --bazelrc file before
// anything else and stops at one it cannot read, with the message and the exit Bazel's client
// gives.
const readingBazel = `#!/bin/sh
for a; do
  case "$a" in
    --bazelrc=*) cat "${a#--bazelrc=}" >/dev/null 2>&1 || { echo "Error: Unable to read .bazelrc file '${a#--bazelrc=}'." >&2; exit 2; } ;;
    --*) ;;
    *) break ;;
  esac
done
exec '@BAZEL@' "$@"
`

// twoUsers is the test as root: staging runs whose scripts try each thing, and the staging user's
// answer to each.
func twoUsers(t *testing.T) {
	f := newRunFixture(t)
	credential := filepath.Join(t.TempDir(), "credential")
	for path, content := range map[string]string{credential: "the server's credential", filepath.Join(f.rec, "credential-path"): credential, filepath.Join(f.rec, "attempt"): ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bazel := filepath.Join(filepath.Dir(f.bazel), "bazel-reading-its-rc-files")
	if err := testexec.WriteFile(bazel, []byte(strings.ReplaceAll(readingBazel, "@BAZEL@", f.bazel)), 0o755); err != nil {
		t.Fatal(err)
	}
	s := testSettings(t, f.origin, bazel)
	s.Arch, s.Path, s.Bazelrc, s.StagingUser = "arm64", f.path, filepath.Join(f.rec, "operator.bazelrc"), "nobody"
	// The test's directories are root's; the staging user's commands run the fake tools in them,
	// read the operator's file and record into rec, as the deployment's image and volume let them.
	for dir, mode := range map[string]os.FileMode{filepath.Dir(f.rec): 0o755, filepath.Dir(f.bazel): 0o755, filepath.Dir(s.Workdir): 0o755, f.rec: 0o777} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"credential-path", "attempt", "operator.bazelrc"} {
		if err := os.Chmod(filepath.Join(f.rec, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Open refuses an operator's file that only the server reads, and admits the same file once
	// the staging user reads it.
	unread := testSettings(t, f.origin, bazel)
	unread.Arch, unread.Path, unread.Bazelrc, unread.StagingUser = "arm64", f.path, filepath.Join(f.rec, "servers-own.bazelrc"), "nobody"
	rc, err := os.ReadFile(s.Bazelrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(unread.Bazelrc, rc, 0o600), os.Chmod(filepath.Dir(unread.Workdir), 0o755)); err != nil {
		t.Fatal(err)
	}
	if r, err := Open(unread); err == nil {
		r.Close()
		t.Errorf("Open admitted the operator's file %s, which only the server reads", unread.Bazelrc)
	}
	if err := os.Chmod(unread.Bazelrc, 0o644); err != nil {
		t.Fatal(err)
	}
	openRunner(t, unread)

	r := openRunner(t, s)
	main := f.origin.tip(t, "main")
	install := filepath.Join(r.archDir("bazel", "output_user_root"), "install")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n",
		".github/scripts/leg-evidence.sh": evidenceThatLeaves(f, tryWrite("bazelisk-home", r.archDir("bazel", "bazelisk")), tryWrite("install", install))})
	result := start(t, r, testRequest("two-users", "automation/merge-bot-run", stagingA, 1, staged, main))
	attempts := f.read(t, "attempts")
	for _, want := range []string{
		"credential refused", "records refused", "git-config refused", "git-move refused", "tools refused", "bazelisk-home refused", "install refused",
		"worktree ok", "history-lock ok", "git-read ok", "mirror ok", "user nobody",
	} {
		if !slices.Contains(attempts, want) {
			t.Errorf("the staging user's attempts are %q, want %q among them", attempts, want)
		}
	}
	if result.Verdict != runner.Green {
		t.Errorf("the run as the staging user is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	server, err := os.ReadFile(filepath.Join(r.archDir("ob", "staging"), "server", "server.pid.txt"))
	if err != nil || syscall.Kill(atoi(t, strings.TrimSpace(string(server))), 0) != nil {
		t.Errorf("the staging client's warm server %q (%v) did not outlive the run", server, err)
	}

	// A file of the staging user's under the install directory, as a lock file Bazel's server opens
	// there is.
	stagingsOwn := filepath.Join(install, "stagings-own", "embedded_tools", "jdk", "bin", "java")
	if err := os.MkdirAll(filepath.Dir(stagingsOwn), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(copyOfSleep(t, stagingsOwn), r.user.uid, r.user.gid); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(r.archDir("ob", "record"), "server", "server.pid.txt")
	for n, leave := range []string{
		// No environment, so no RUNNER_TRACKING_ID.
		"env -i sleep 600 </dev/null >/dev/null 2>&1 &\necho $! >> \"$rec/planted\"\n",
		// Each named in the record client's file, in its server's form: the system's sleep, a file
		// of root's, the server's, outside the install directory; and the staging user's file in it.
		leaveProcess("sleep", r.archDir("ob", "record"), record),
		leaveProcess(stagingsOwn, r.archDir("ob", "record"), record),
	} {
		push := strconv.Itoa(n + 2)
		left := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/"+push, main, map[string]string{".github/scripts/leg-evidence.sh": evidenceThatLeaves(f, leave)})
		if result := start(t, r, testRequest("left-"+push, "automation/merge-bot-run", stagingA, n+2, left, main)); result.Verdict != runner.Green {
			t.Errorf("the run that leaves %q is %s %q: %+v", leave, result.Verdict, result.Reason, result.Checks)
		}
		endedPlanted(t, f, 2*(n+1))
	}
}

// tryWrite is a script line that tries to make a directory in dir, and records as what whether the
// staging user could.
func tryWrite(what, dir string) string {
	return "if mkdir -p '" + filepath.Join(dir, "written-by-the-staging-user") + "' 2>/dev/null; then echo '" + what + " ok'; else echo '" + what + " refused'; fi >> \"$rec/attempts\"\n"
}

// A reset changes the owner only of an entry of the working tree that is not the staging user's
// already, since a change of owner changes an entry's ctime, which Bazel's warm server and git's
// index read as a change of the file. The pod has one user, which stands here for the staging user
// over a tree it owns, and for a staging user of another id or group over a tree it does not.
func TestOwnTreeChangesTheOwnerOnlyOfWhatIsNotTheStagingUsers(t *testing.T) {
	dir := t.TempDir()
	for path, content := range map[string]string{"a.txt": "a\n", "sub/b.txt": "b\n", ".git/config": "[core]\n"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	as := func(uid, gid int) stagingUser {
		return stagingUser{uid: uid, gid: gid, credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	}
	none := func(string, int, int) error { return nil }
	uid, gid := os.Getuid(), os.Getgid()
	if got := handedOver(t, as(uid, gid), dir, none); len(got) != 0 {
		t.Errorf("ownTree over a tree of the staging user's changed the owner of %q, want none", got)
	}
	for name, u := range map[string]stagingUser{"another id": as(uid+1, gid), "another group": as(uid, gid+1)} {
		if got, want := handedOver(t, u, dir, none), []string{"a.txt", "sub", "sub/b.txt"}; !slices.Equal(got, want) {
			t.Errorf("ownTree for a staging user of %s changed the owner of %q, want %q", name, got, want)
		}
	}
}

// A reset hands the staging user what its checkout wrote and nothing else: a first ownTree changes
// the owner of every entry, a second over the unchanged tree of none, and one after a checkout of
// another commit of the entries that checkout wrote alone. The test needs two users: it runs itself
// again under sudo as root, the server, with the staging user nobody.
func TestOwnTreeHandsOverOnlyWhatACheckoutWrote(t *testing.T) {
	asRoot(t, func(t *testing.T) {
		o := newOrigin(t, map[string]string{"a.txt": "a\n", "sub/b.txt": "b\n"}, 1)
		dir := filepath.Join(t.TempDir(), "checkout")
		runGit(t, filepath.Dir(dir), nil, "clone", "--quiet", o.url()+"/"+o.repo+".git", dir)
		nobody, err := lookupStagingUser("nobody")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := handedOver(t, nobody, dir, os.Lchown), []string{"a.txt", "counter.txt", "sub", "sub/b.txt"}; !slices.Equal(got, want) {
			t.Errorf("the first ownTree changed the owner of %q, want each entry %q", got, want)
		}
		if got := handedOver(t, nobody, dir, os.Lchown); len(got) != 0 {
			t.Errorf("a second ownTree over the unchanged tree changed the owner of %q, want none", got)
		}
		second := o.commit(t, "second", o.tip(t, "main"), map[string]string{"sub/c.txt": "c\n", "d/d.txt": "d\n"})
		runGit(t, dir, nil, "fetch", "--quiet", "origin", "second")
		runGit(t, dir, nil, "checkout", "--quiet", "--detach", second)
		if got, want := handedOver(t, nobody, dir, os.Lchown), []string{"d", "d/d.txt", "sub/c.txt"}; !slices.Equal(got, want) {
			t.Errorf("the ownTree after a checkout of another commit changed the owner of %q, want only the entries it wrote %q", got, want)
		}
	})
}

// handedOver runs u's ownTree over dir, its .git left out, with each change of owner through chown,
// and answers the entries whose owner it changed.
func handedOver(t *testing.T, u stagingUser, dir string, chown func(string, int, int) error) []string {
	t.Helper()
	var changed []string
	u.chown = func(path string, uid, gid int) error {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		changed = append(changed, rel)
		return chown(path, uid, gid)
	}
	if err := u.ownTree(dir, filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	return changed
}
