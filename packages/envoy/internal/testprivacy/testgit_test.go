//go:build privacyharness

package testprivacy

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These git-only test helpers preserve daemon/internal/fixturegit's behavior
// without importing that module's internal packages across Go's boundary.
// They are private to this tagged peer, not a second general git/jj runner.
type gitTestRunner struct {
	t   testing.TB
	env []string
}

func compiledGit(t testing.TB) string {
	t.Helper()
	var passed []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		path := dir + string(filepath.Separator) + "git"
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		passed = append(passed, path)
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		var magic [4]byte
		_, err = io.ReadFull(file, magic[:])
		_ = file.Close()
		if err != nil {
			continue
		}
		switch string(magic[:]) {
		case "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
			return path
		}
	}
	if len(passed) == 0 {
		t.Fatal("PATH holds no git at all: this test runs a real git")
	}
	t.Fatalf("no git on PATH is a compiled program, so none is a real git: %s", strings.Join(passed, ", "))
	return ""
}

func isolatedGitRunner(t testing.TB, home string) gitTestRunner {
	t.Helper()
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		drop := false
		for _, prefix := range []string{"LEGION_", "GIT_", "JJ_", "GH_", "GITHUB_", "PUBLIC_LEAK_CHECK"} {
			if strings.HasPrefix(key, prefix) {
				drop = true
				break
			}
		}
		switch key {
		case "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SSH_AUTH_SOCK", "SSH_ASKPASS", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN":
			drop = true
		}
		if !drop {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_STATE_HOME="+filepath.Join(home, ".local", "state"), "JJ_CONFIG="+filepath.Join(home, "no-jj-config.toml"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid", "GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid", "JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid")
	return gitTestRunner{t: t, env: env}
}

func (r gitTestRunner) With(extra ...string) gitTestRunner {
	env := make([]string, 0, len(r.env)+len(extra))
	env = append(append(env, r.env...), extra...)
	return gitTestRunner{t: r.t, env: env}
}
func (r gitTestRunner) Run(dir string, argv ...string) string {
	r.t.Helper()
	out, err := r.Try(dir, argv...)
	if err != nil {
		r.t.Fatalf("%s in %s: %v\n%s", strings.Join(argv, " "), dir, err, out)
	}
	return strings.TrimSpace(out)
}
func (r gitTestRunner) Try(dir string, argv ...string) (string, error) {
	r.t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGitTestRunnerKeepsItsIsolationAndIndependentOverrides(t *testing.T) {
	for key, value := range map[string]string{"LEGION_WORKSPACE": "outside", "GIT_DIR": "outside", "JJ_REPO": "outside", "GH_TOKEN": "outside", "GITHUB_TOKEN": "outside", "PUBLIC_LEAK_CHECK": "outside", "SSH_AUTH_SOCK": "outside", "OMP_SESSION_SQL_DSN": "outside"} {
		t.Setenv(key, value)
	}
	home := t.TempDir()
	base := isolatedGitRunner(t, home)
	changed := base.With("GIT_ALLOW_PROTOCOL=https")
	read := func(env []string, key string) string {
		value := ""
		for _, entry := range env {
			if name, found, ok := strings.Cut(entry, "="); ok && name == key {
				value = found
			}
		}
		return value
	}
	for _, key := range []string{"LEGION_WORKSPACE", "GIT_DIR", "JJ_REPO", "GH_TOKEN", "GITHUB_TOKEN", "PUBLIC_LEAK_CHECK", "SSH_AUTH_SOCK", "OMP_SESSION_SQL_DSN"} {
		if read(base.env, key) != "" {
			t.Fatalf("fixture inherited %s", key)
		}
	}
	if read(base.env, "HOME") != home || read(base.env, "GIT_ALLOW_PROTOCOL") != "file" || read(changed.env, "GIT_ALLOW_PROTOCOL") != "https" || read(base.env, "GIT_CONFIG_NOSYSTEM") != "1" {
		t.Fatal("fixture defaults or independent last-value-wins overrides changed")
	}
}
