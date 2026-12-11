package testgit_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestMain(m *testing.M) {
	testgit.Main(m)
}

func TestGitIgnoresInheritedRepositoryAndConfiguration(t *testing.T) {
	decoy := testgit.Init(t, map[string]string{"decoy.txt": "untouched\n"})
	fixture := testgit.Init(t, map[string]string{"fixture.txt": "base\n"})
	decoyHead := testgit.Git(t, decoy, "rev-parse", "HEAD")
	index := filepath.Join(decoy, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("[testgit]\n inheritedFile = decoy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"GIT_DIR":               filepath.Join(decoy, ".git"),
		"GIT_WORK_TREE":         decoy,
		"GIT_INDEX_FILE":        index,
		"GIT_CONFIG_COUNT":      "1",
		"GIT_CONFIG_KEY_0":      "testgit.inherited",
		"GIT_CONFIG_VALUE_0":    "decoy",
		"GIT_CONFIG_PARAMETERS": "'testgit.parameters=decoy'",
		"GIT_CONFIG_GLOBAL":     config,
		"GIT_CONFIG_SYSTEM":     config,
	} {
		t.Setenv(key, value)
	}
	// Both negative controls can reach only the owned decoy. Dir and -C alone do not fence Git.
	plain := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", fixture}, args...)...)
		cmd.Dir = fixture
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("owned Git negative control: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := plain("rev-parse", "--show-toplevel"); got != decoy {
		t.Fatalf("negative control read %s, want the owned decoy %s", got, decoy)
	}
	if got := plain("config", "--get", "testgit.inherited"); got != "decoy" {
		t.Fatalf("injected-config negative control = %q, want decoy", got)
	}
	if got := testgit.Git(t, fixture, "rev-parse", "--show-toplevel"); got != fixture {
		t.Fatalf("isolated Git read %s, want fixture %s", got, fixture)
	}
	if got := testgit.Git(t, fixture, "config", "--list"); strings.Contains(got, "testgit.") {
		t.Fatalf("isolated Git inherited configuration: %s", got)
	}
	testgit.Commit(t, fixture, map[string]string{"fixture.txt": "head\n"}, nil, "fixture head")
	if got := testgit.Git(t, fixture, "show", "HEAD:fixture.txt"); got != "head" {
		t.Fatalf("fixture commit = %q, want head", got)
	}
	if got := testgit.Git(t, decoy, "rev-parse", "HEAD"); got != decoyHead {
		t.Fatalf("decoy HEAD changed from %s to %s", decoyHead, got)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the owned decoy index changed: %v", err)
	}
	if got := testgit.Git(t, decoy, "status", "--porcelain"); got != "" {
		t.Fatalf("the owned decoy worktree changed: %s", got)
	}
}

// Guard leaves the home where it is, so the default attributes and excludes files under it reach
// a Git that inherits the process unless the GIT_CONFIG_COUNT pairs fence them.
func TestGuardFencesTheHomesAttributesAndExcludesFiles(t *testing.T) {
	fixture := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	testgit.Write(t, fixture, map[string]string{"b.planted": "untracked\n"})
	config := t.TempDir()
	testgit.Write(t, config, map[string]string{
		"git/attributes": "*.sh quality-class=planted\n",
		"git/ignore":     "*.planted\n",
	})
	t.Setenv("XDG_CONFIG_HOME", config)
	plain := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", fixture}, args...)...)
		cmd.Dir = fixture
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := plain("check-attr", "quality-class", "--", "a.sh"); got != "a.sh: quality-class: unspecified" {
		t.Fatalf("guarded Git read the home's attributes file: %q", got)
	}
	if got := plain("status", "--porcelain"); got != "?? b.planted" {
		t.Fatalf("guarded Git read the home's excludes file: status %q", got)
	}
	// The negative control: a Git that reads none of the pairs reads both files of the same home.
	t.Setenv("GIT_CONFIG_COUNT", "0")
	if got := plain("check-attr", "quality-class", "--", "a.sh"); got != "a.sh: quality-class: planted" {
		t.Fatalf("attributes negative control = %q, want the home's planted class", got)
	}
	if got := plain("status", "--porcelain"); got != "" {
		t.Fatalf("excludes negative control: status %q, want the planted file ignored", got)
	}
}
