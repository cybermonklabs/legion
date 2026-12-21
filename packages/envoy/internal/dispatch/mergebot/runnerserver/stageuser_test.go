package runnerserver

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// twoUsersHelper marks the test binary that TestTheStagingUserReachesOnlyWhatIsItsOwn re-executes
// as root, the runner's server, with the staging user nobody.
const twoUsersHelper = "RUNNERSERVER_TWO_USERS_HELPER"

// asRoot skips the test on a machine where sudo cannot run a command as root without a password,
// and fails it in CI, which can.
func asRoot(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the staging user's proof needs Linux")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	probe := exec.CommandContext(ctx, "sudo", "-n", "/bin/true")
	probe.Stdout, probe.Stderr = &out, &out
	if err := children.run(probe); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("the staging user's proof needs sudo -n: %v: %s", err, out.Bytes())
		}
		t.Skipf("the staging user's proof needs sudo -n: %v: %s", err, out.Bytes())
	}
}

// A staging's code runs as the staging user, which writes the working tree and the history lock,
// and reads the checkout's git data and the mirror, and cannot read the server's credentials or
// records, write the checkout's .git/config, move its .git, or write the runner's tools. The test
// needs two users: it runs itself again under sudo as root, the server, with the staging user
// nobody.
func TestTheStagingUserReachesOnlyWhatIsItsOwn(t *testing.T) {
	if os.Getenv(twoUsersHelper) != "" {
		twoUsers(t)
		return
	}
	asRoot(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	helper := exec.Command("sudo", "-n", "/usr/bin/env", "-i", "PATH="+os.Getenv("PATH"), twoUsersHelper+"=1",
		self, "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1", "-test.timeout=10m")
	helper.Stdout, helper.Stderr = &out, &out
	if err := children.run(helper); err != nil || !bytes.Contains(out.Bytes(), []byte("--- PASS: "+t.Name())) {
		t.Fatalf("the helper as root: %v\n%s", err, out.Bytes())
	}
}

// twoUsers is the test as root: a staging run whose table script tries each thing, and the
// staging user's answer to each.
func twoUsers(t *testing.T) {
	if os.Getuid() != 0 {
		t.Fatalf("the helper runs as user %d, not root", os.Getuid())
	}
	f := newRunFixture(t)
	credential := filepath.Join(t.TempDir(), "credential")
	for path, content := range map[string]string{credential: "the server's credential", filepath.Join(f.rec, "credential-path"): credential, filepath.Join(f.rec, "attempt"): ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := testSettings(t, f.origin, f.bazel)
	s.Arch, s.Path, s.Bazelrc, s.StagingUser = "arm64", f.path, filepath.Join(f.rec, "operator.bazelrc"), "nobody"
	// The test's directories are root's; the staging user's commands run the fake tools in them and
	// record into rec, as the deployment's image and volume let them.
	for dir, mode := range map[string]os.FileMode{filepath.Dir(f.rec): 0o755, filepath.Dir(f.bazel): 0o755, filepath.Dir(s.Workdir): 0o755, f.rec: 0o777} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"credential-path", "attempt"} {
		if err := os.Chmod(filepath.Join(f.rec, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := openRunner(t, s)
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("two-users", "automation/merge-bot-run", stagingA, 1, staged, main))
	attempts := f.read(t, "attempts")
	for _, want := range []string{
		"credential refused", "records refused", "git-config refused", "git-move refused", "tools refused",
		"worktree ok", "history-lock ok", "git-read ok", "mirror ok", "user nobody",
	} {
		if !slices.Contains(attempts, want) {
			t.Errorf("the staging user's attempts are %q, want %q among them", attempts, want)
		}
	}
	if result.Verdict != runner.Green {
		t.Errorf("the run as the staging user is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
}
