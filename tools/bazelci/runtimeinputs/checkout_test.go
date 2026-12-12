package runtimeinputs

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func isolateCheckout(t *testing.T) {
	t.Helper()
	// The code under test inherits this process too. Clear repository/session coordinates,
	// not only the setup command's environment, before any Git or jj process starts.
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
		"GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid", "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid",
		"JJ_CONFIG": home + "/jj.toml",
	} {
		t.Setenv(name, value)
	}
	writeFixture(t, home+"/jj.toml", "[user]\nname = \"Fixture\"\nemail = \"fixture@example.invalid\"\n", 0o644)
}

func checkoutCommand(t *testing.T, root, name string, args ...string) string {
	t.Helper()
	out, diagnostic, err := command(root, nil, name, args...)
	if err != nil {
		t.Fatalf("fixture %s %v: %v: %s", name, args, err, diagnostic)
	}
	return strings.TrimSpace(string(out))
}

func makeCheckout(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkoutCommand(t, root, "git", "init", "-q", "-b", "main")
	writeFixture(t, root+"/.gitignore", "ignored.txt\n", 0o644)
	writeFixture(t, root+"/tracked.txt", "first\n", 0o644)
	checkoutCommand(t, root, "git", "add", ".gitignore", "tracked.txt")
	checkoutCommand(t, root, "git", "commit", "-q", "-m", "first")
	return root
}

func TestCheckoutIdentityAndVerification(t *testing.T) {
	isolateCheckout(t)
	read := func(root string) map[string]any {
		t.Helper()
		value, err := Checkout(root)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	id := func(root string) string { t.Helper(); return identityOf(t, read(root)) }
	t.Run("git", func(t *testing.T) {
		root := makeCheckout(t)
		baseline := read(root)
		current := identityOf(t, baseline)
		if baseline["jj"] != nil || baseline["shallow"] != "false" || baseline["ref"] != "refs/heads/main" {
			t.Fatalf("wrong initial checkout facts: %#v", baseline)
		}
		if err := VerifyCheckout(root, current); err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []string{"", "not-an-identity", current + "\n"} {
			if err := VerifyCheckout(root, invalid); err == nil || !strings.Contains(err.Error(), "missing or invalid") {
				t.Errorf("invalid inherited state %q: %v", invalid, err)
			}
		}
		writeFixture(t, root+"/ignored.txt", "ignored first", 0o644)
		if id(root) != current {
			t.Fatal("ignored bytes changed identity")
		}
		writeFixture(t, root+"/ignored.txt", "ignored changed", 0o644)
		if err := os.Chtimes(root+"/tracked.txt", time.Unix(1, 0), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		checkoutCommand(t, root, "git", "update-index", "--refresh")
		if id(root) != current {
			t.Fatal("mutable index stat cache changed identity")
		}
		writeFixture(t, root+"/tracked.txt", "worktree\x00binary\n", 0o644)
		worktree := read(root)
		if identityOf(t, worktree) == current || worktree["status"] == baseline["status"] || worktree["diff"] == baseline["diff"] {
			t.Fatal("tracked status/binary diff omitted")
		}
		if err := VerifyCheckout(root, current); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("stale verification: %v", err)
		}
		checkoutCommand(t, root, "git", "add", "tracked.txt")
		indexed := read(root)
		if indexed["index"] == worktree["index"] || identityOf(t, indexed) == identityOf(t, worktree) {
			t.Fatal("semantic index omitted")
		}
		writeFixture(t, root+"/untracked\xff.txt", "first untracked", 0o644)
		untracked := id(root)
		writeFixture(t, root+"/untracked\xff.txt", "changed untracked", 0o644)
		if id(root) == untracked {
			t.Fatal("nonignored untracked bytes omitted")
		}
		untracked = id(root)
		if err := os.Chmod(root+"/untracked\xff.txt", 0o755); err != nil {
			t.Fatal(err)
		}
		if id(root) == untracked {
			t.Fatal("untracked executable mode omitted")
		}
		if err := os.Symlink("missing-target", root+"/untracked-link"); err != nil {
			t.Fatal(err)
		}
		symlink := read(root)
		if symlink["untracked"].(map[string]any)["untracked-link"].(map[string]any)["mode"] != "symlink" {
			t.Fatal("untracked symlink mode omitted")
		}
		if err := os.Remove(root + "/untracked-link"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("different-target\xff", root+"/untracked-link"); err != nil {
			t.Fatal(err)
		}
		if id(root) == identityOf(t, symlink) {
			t.Fatal("symlink text omitted")
		}
		checkoutCommand(t, root, "git", "add", ".")
		checkoutCommand(t, root, "git", "commit", "-q", "-m", "second")
		committed := read(root)
		if committed["head"] == baseline["head"] || committed["history"] == baseline["history"] {
			t.Fatal("head/history transition omitted")
		}
		checkoutCommand(t, root, "git", "checkout", "-q", "-b", "unicode-\u00a0")
		unicodeRef := read(root)
		if unicodeRef["ref"] != "refs/heads/unicode-\u00a0" || identityOf(t, unicodeRef) == identityOf(t, committed) {
			t.Fatal("Unicode ref bytes were normalized or omitted")
		}
		checkoutCommand(t, root, "git", "checkout", "-q", "--detach")
		detached := read(root)
		if detached["ref"] != nil || identityOf(t, committed) == identityOf(t, detached) {
			t.Fatal("symbolic ref transition omitted")
		}
		shallow := filepath.Join(t.TempDir(), "shallow")
		checkoutCommand(t, filepath.Dir(shallow), "git", "clone", "-q", "--depth", "1", "file://"+root, shallow)
		shallowFacts := read(shallow)
		if shallowFacts["shallow"] != "true" || shallowFacts["history"] == detached["history"] {
			t.Fatal("shallow boundary/history omitted")
		}
		checkoutCommand(t, shallow, "git", "fetch", "-q", "--unshallow")
		if read(shallow)["shallow"] != "false" {
			t.Fatal("unshallow transition omitted")
		}
	})
	t.Run("colocated-jj", func(t *testing.T) {
		jj, err := exec.LookPath("jj")
		if err != nil {
			t.Fatal("jj is required for colocated checkout coverage; text-checks installs it")
		}
		root := makeCheckout(t)
		checkoutCommand(t, root, "jj", "git", "init", "--colocate")
		// A relative PATH entry still selects real jj; it must not silently become Git-only.
		if err := os.Mkdir(root+"/.jj/fixture-tools", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(jj, root+"/.jj/fixture-tools/jj"); err != nil {
			t.Fatal(err)
		}
		t.Chdir(root)
		t.Setenv("PATH", ".jj/fixture-tools:"+os.Getenv("PATH"))
		before := read(root)
		if before["jj"] == nil {
			t.Fatal("colocated checkout omitted jj provenance")
		}
		current := identityOf(t, before)
		if err := VerifyCheckout(root, current); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, root+"/ignored.txt", "ignored jj bytes", 0o644)
		if id(root) != current {
			t.Fatal("ignored bytes changed jj identity")
		}
		writeFixture(t, root+"/tracked.txt", "actual jj working-copy snapshot\n", 0o644)
		after := read(root)
		if after["head"] != before["head"] || reflect.DeepEqual(after["jj"], before["jj"]) {
			t.Fatal("working-copy snapshot was replaced by Git HEAD equivalence")
		}
		for _, key := range []string{"current", "diff", "from_git_head"} {
			if after["jj"].(map[string]any)[key] == before["jj"].(map[string]any)[key] {
				t.Errorf("jj %s fact omitted", key)
			}
		}
		if err := VerifyCheckout(root, current); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("stale jj state accepted: %v", err)
		}
		current = id(root)
		checkoutCommand(t, root, jj, "new", "-m", "new working copy")
		if id(root) == current {
			t.Fatal("jj @/parents/nonempty transition omitted")
		}
	})
}
