package testbaseline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

func TestCommitsResolveInNativeAndBazelCheckouts(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir change the process environment and working directory.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "GIT_") ||
			strings.HasPrefix(name, "JJ_") || strings.HasPrefix(name, "GH_") ||
			strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "OMP_SESSION_") ||
			name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS" {
			fixtureenv.Unset(t, name)
		}
	}
	// exec.Command looks up git on the process PATH, even when a child has its own environment.
	wrapper, _ := os.Stat("/opt/legion/bin/git")
	var path []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		git, err := os.Stat(filepath.Join(dir, "git"))
		if err == nil && wrapper != nil && os.SameFile(wrapper, git) {
			continue
		}
		path = append(path, dir)
	}
	home := t.TempDir()
	for name, value := range map[string]string{
		"PATH":                strings.Join(path, string(os.PathListSeparator)),
		"HOME":                home,
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_STATE_HOME":      filepath.Join(home, ".state"),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_ALLOW_PROTOCOL":  "file",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "fixture",
		"GIT_AUTHOR_EMAIL":    "fixture@example.com",
		"GIT_COMMITTER_NAME":  "fixture",
		"GIT_COMMITTER_EMAIL": "fixture@example.com",
		"GIT_AUTHOR_DATE":     "2000-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE":  "2000-01-01T00:00:00Z",
	} {
		t.Setenv(name, value)
	}

	checkout := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = checkout
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet", "--template=", "--initial-branch=main")
	git("commit", "--quiet", "--allow-empty", "--message=earlier")
	earlier := git("rev-parse", "--verify", "HEAD^{commit}")
	git("commit", "--quiet", "--allow-empty", "--message=head")
	head := git("rev-parse", "--verify", "HEAD^{commit}")
	if earlier == head {
		t.Fatal("fixture must hold two distinct commits")
	}

	const pkg = "packages/envoy/internal/testbaseline"
	checkoutPkg := filepath.Join(checkout, pkg)
	if err := os.MkdirAll(checkoutPkg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".bazelversion"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srcdir := t.TempDir()
	root := filepath.Join(srcdir, "_main")
	runfilesPkg := filepath.Join(root, pkg)
	if err := os.MkdirAll(runfilesPkg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(checkout, ".bazelversion"), filepath.Join(root, ".bazelversion")); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"native", "bazel-runfiles"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "native" {
				fixtureenv.Unset(t, "TEST_SRCDIR", "TEST_WORKSPACE", "TEST_TARGET")
				t.Chdir(checkoutPkg)
			} else {
				t.Setenv("TEST_SRCDIR", srcdir)
				t.Setenv("TEST_WORKSPACE", "_main")
				t.Setenv("TEST_TARGET", "@@//"+pkg+":testbaseline_test")
				t.Chdir(runfilesPkg)
			}
			t.Setenv(Variable, " \t"+earlier[:12]+"\n")
			t.Setenv(MainVariable, head[:12])
			if got := Commit(t); got != earlier {
				t.Errorf("Commit(t) = %q, want earlier commit %q, not HEAD %q", got, earlier, head)
			}
			if got := MainCommit(t); got != head {
				t.Errorf("MainCommit(t) = %q, want %q", got, head)
			}
		})
	}
}
