// Package testgit makes the temporary Git repositories the quality tool's tests read. Each
// repository lives in the test's own t.TempDir. Every git command this package runs stands in that
// repository and inherits no GIT_* variable of the process, since one can name another repository
// or add configuration, and it runs with a fixed identity and without the user's or the system's
// Git configuration, so no other repository, signing key or hook of the machine reaches a fixture.
// The code under test runs its own commands with the process's whole environment.
package testgit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Env is the environment every git command of a test runs with.
func Env() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	return append(env,
		"GIT_AUTHOR_NAME=quality test",
		"GIT_AUTHOR_EMAIL=quality@example.invalid",
		"GIT_COMMITTER_NAME=quality test",
		"GIT_COMMITTER_EMAIL=quality@example.invalid",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
}

// Git runs git in repo and returns its standard output with the trailing newline removed. A
// failure fails the test and names the command and its standard error.
func Git(t testing.TB, repo string, args ...string) string {
	t.Helper()
	return gitAt(t, repo, nil, args...)
}

func gitAt(t testing.TB, repo string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(Env(), extraEnv...)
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
