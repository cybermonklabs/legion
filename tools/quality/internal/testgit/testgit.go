// Package testgit makes the temporary Git repositories the quality tool's tests read. Each
// repository lives in the test's own t.TempDir. Every git command this package runs stands in that
// repository and inherits no GIT_* variable of the process, since one can name another repository
// or add configuration, and it runs with a fixed identity and without the user's or the system's
// Git configuration, so no other repository, signing key or hook of the machine reaches a fixture.
// The code under test runs its own commands with the process's environment, which Guard fences.
package testgit

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

// Env gives a Git child an owned home, a fixed identity and the fences, and no inherited
// repository, configuration or credentials: it drops every GIT_* variable of the process and
// every other guarded one, and the fences it appends after are its own.
func Env(home string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return guarded(key) || key == "HOME" || key == "XDG_CONFIG_HOME" || key == "XDG_STATE_HOME"
	})
	env = append(env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"GIT_AUTHOR_NAME=quality test",
		"GIT_AUTHOR_EMAIL=quality@example.invalid",
		"GIT_COMMITTER_NAME=quality test",
		"GIT_COMMITTER_EMAIL=quality@example.invalid",
	)
	return append(env, fences...)
}

func guarded(key string) bool {
	for _, prefix := range []string{"GIT_", "JJ_", "LEGION_", "GH_", "GITHUB_", "PUBLIC_LEAK_CHECK"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	switch key {
	case "SSH_AUTH_SOCK", "SSH_ASKPASS", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN":
		return true
	}
	return false
}

// fences are the Git settings Guard puts on the test process and Env on each of testgit's own Git
// children: no transport but local files, no prompt, no system or global configuration file, and,
// through the GIT_CONFIG_COUNT pairs git reads as it reads `-c`, no default attributes or excludes
// file. Git reads those two ($XDG_CONFIG_HOME/git/attributes and git/ignore, else under
// $HOME/.config) whatever GIT_CONFIG_GLOBAL names, and Guard leaves the home where it is.
var fences = []string{
	"GIT_ALLOW_PROTOCOL=file",
	"GIT_TERMINAL_PROMPT=0",
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_GLOBAL=" + os.DevNull,
	"GIT_CONFIG_COUNT=2",
	"GIT_CONFIG_KEY_0=core.attributesFile",
	"GIT_CONFIG_VALUE_0=" + os.DevNull,
	"GIT_CONFIG_KEY_1=core.excludesFile",
	"GIT_CONFIG_VALUE_1=" + os.DevNull,
}

// Guard protects code under test that starts Git with the process's own environment, as
// packages/daemon/internal/fixtureenv's Guard does for the daemon's tests: it takes every
// variable that could lead Git to another repository, configuration or credential out of the
// process, keeping the test inputs, and sets the fences on it. HOME, the XDG directories and PATH
// stay as they are, so the caches a test reads under the home (the Go module cache,
// run.DefaultCache) outlive it, and the tests' fake Git and helper-binary protocols keep working.
// testgit's own Git children get a home of their own through Env.
func Guard() error {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if guarded(key) && key != "GITHUB_ACTIONS" && !strings.HasPrefix(key, "LEGION_TEST_") && !strings.HasPrefix(key, "LEGION_E2E") {
			if err := os.Unsetenv(key); err != nil {
				return err
			}
		}
	}
	for _, entry := range fences {
		key, value, _ := strings.Cut(entry, "=")
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return nil
}

// Main guards an entire test process and runs its tests. It makes and removes nothing, so a
// helper copy of the test binary that ends inside m.Run leaves nothing behind. A TestMain with a
// helper-child branch handles that branch before calling Main.
func Main(m *testing.M) {
	if err := Guard(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}

// Git runs git in repo and returns its standard output with the trailing newline removed. A
// failure fails the test and names the command and its standard error.
func Git(t testing.TB, repo string, args ...string) string {
	t.Helper()
	return gitAt(t, repo, nil, args...)
}

func gitAt(t testing.TB, repo string, extraEnv []string, args ...string) string {
	t.Helper()
	var err error
	if repo, err = filepath.Abs(repo); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(Env(t.TempDir()), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimRight(stdout.String(), "\n")
}

// Init makes a repository in a new temporary directory, writes files (repository-relative
// slash paths to their contents) and commits them. It returns the repository's directory.
func Init(t testing.TB, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	Git(t, repo, "init", "-q", "-b", "main")
	Commit(t, repo, files, nil, "base")
	return repo
}

// Commit writes files, removes the paths of remove, and commits every change of the work tree.
// It returns the new commit's SHA.
func Commit(t testing.TB, repo string, files map[string]string, remove []string, message string) string {
	t.Helper()
	return CommitAt(t, repo, files, remove, message, time.Time{})
}

// CommitAt is Commit with the author and committer date when; a zero when leaves Git's own.
func CommitAt(t testing.TB, repo string, files map[string]string, remove []string, message string, when time.Time) string {
	t.Helper()
	Write(t, repo, files)
	for _, p := range remove {
		if err := os.Remove(filepath.Join(repo, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	Git(t, repo, "add", "-A")
	var env []string
	if !when.IsZero() {
		stamp := when.UTC().Format(time.RFC3339)
		env = []string{"GIT_AUTHOR_DATE=" + stamp, "GIT_COMMITTER_DATE=" + stamp}
	}
	gitAt(t, repo, env, "commit", "-q", "--allow-empty", "--no-verify", "-m", message)
	return Git(t, repo, "rev-parse", "HEAD")
}

// Write writes files into the work tree without committing them.
func Write(t testing.TB, repo string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(repo, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
