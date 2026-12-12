package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

func TestCheckoutCommand(t *testing.T) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "JJ_") || strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "OMP_SESSION_") || name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS" {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home + "/.config", "XDG_STATE_HOME": home + "/.local/state",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_ALLOW_PROTOCOL": "file", "GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid", "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid", "JJ_CONFIG": home + "/jj.toml",
	} {
		t.Setenv(name, value)
	}
	write(t, home+"/jj.toml", "[user]\nname = \"Fixture\"\nemail = \"fixture@example.invalid\"\n", 0o644)
	for _, colocated := range []bool{false, true} {
		name := "git"
		if colocated {
			name = "colocated-jj"
		}
		t.Run(name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			command := func(name string, args ...string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, name, args...)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("fixture %s %v: %v: %s", name, args, err, out)
				}
			}
			command("git", "init", "-q", "-b", "main")
			write(t, root+"/tracked", "first", 0o644)
			command("git", "add", "tracked")
			command("git", "commit", "-q", "-m", "first")
			if colocated {
				command("jj", "git", "init", "--colocate")
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{"--root", root, "checkout"}, &stdout, &stderr)
			value, err := runtimeinputs.Checkout(root)
			if err != nil {
				t.Fatal(err)
			}
			id, err := inputidentity.Identity(value)
			if err != nil {
				t.Fatal(err)
			}
			if code != 0 || stdout.String() != "LEGION_CHECKOUT_STATE="+id+"\n" || stderr.Len() != 0 {
				t.Fatalf("checkout producer: exit %d stdout %q stderr %q", code, &stdout, &stderr)
			}
			t.Setenv("LEGION_CHECKOUT_STATE", id)
			stdout.Reset()
			stderr.Reset()
			code = run([]string{"checkout", "--verify", "--root", root}, &stdout, &stderr)
			if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("silent verification: exit %d stdout %q stderr %q", code, &stdout, &stderr)
			}
			for _, invalid := range []string{"", "not-an-identity"} {
				t.Setenv("LEGION_CHECKOUT_STATE", invalid)
				assertCommandFailure(t, []string{"checkout", "--root", root, "--verify"}, "missing or invalid")
			}
			t.Setenv("LEGION_CHECKOUT_STATE", id)
			write(t, root+"/tracked", "changed after export", 0o644)
			assertCommandFailure(t, []string{"checkout", "--root", root, "--verify"}, "LEGION_CHECKOUT_STATE is stale")
			if os.Getenv("LEGION_CHECKOUT_STATE") != id {
				t.Fatal("verification refreshed inherited identity")
			}
		})
	}
}
