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

func keptByGuard(key string) bool {
	switch key {
	case "GITHUB_ACTIONS", "LEGION_DEADLINE_END", "LEGION_ACTION_DEADLINE_MS":
		return true
	}
	return strings.HasPrefix(key, "LEGION_TEST_") || strings.HasPrefix(key, "LEGION_E2E")
}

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

// Guard unsets the process's variables that Env withholds from git commands, other than HOME and
// the XDG directories, and sets Env's git fences. It keeps GITHUB_ACTIONS, LEGION_TEST_*,
// LEGION_E2E* and the deadlines a test wrapper hands the binary, LEGION_DEADLINE_END and
// LEGION_ACTION_DEADLINE_MS, so that testwait.Run, which Main calls after Guard, can read them.
func Guard() error {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if guarded(key) && !keptByGuard(key) {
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

func Main(m *testing.M) {
	if err := Guard(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}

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

func Init(t testing.TB, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	Git(t, repo, "init", "-q", "-b", "main")
	Commit(t, repo, files, nil, "base")
	return repo
}

func Commit(t testing.TB, repo string, files map[string]string, remove []string, message string) string {
	t.Helper()
	return CommitAt(t, repo, files, remove, message, time.Time{})
}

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
