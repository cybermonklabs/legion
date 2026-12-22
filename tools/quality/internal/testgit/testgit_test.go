package testgit_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestMain(m *testing.M) {
	testgit.Main(m)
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
