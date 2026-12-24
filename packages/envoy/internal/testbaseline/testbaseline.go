package testbaseline

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const (
	Variable     = "BASELINE_SHA"
	MainVariable = "MAIN_BASELINE_SHA"
)

func Commit(t testing.TB) string {
	t.Helper()
	return commitOf(t, Variable, "name the commit this build is compared with. "+
		"For an ordinary main-targeted comparison, use "+Variable+"=$(git merge-base origin/main HEAD). "+
		"For a child stacked on another branch, use that branch's head. "+
		"For a historical comparison, use the fixed commit named by the calling test's run command")
}

func MainCommit(t testing.TB) string {
	t.Helper()
	return commitOf(t, MainVariable, "name the commit of main's build that the run command in the "+
		"calling test's file sets "+MainVariable+" to")
}

func commitOf(t testing.TB, variable, advice string) string {
	t.Helper()
	named := strings.TrimSpace(os.Getenv(variable))
	if named == "" {
		t.Fatalf("%s is unset: %s", variable, advice)
	}
	out, err := exec.Command("git", "rev-parse", "--verify", "--quiet", named+"^{commit}").Output()
	commit := strings.TrimSpace(string(out))
	if err != nil || commit == "" {
		t.Fatalf("%s=%s names no commit this checkout holds (git rev-parse --verify: %v)", variable, named, err)
	}
	return commit
}

func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
