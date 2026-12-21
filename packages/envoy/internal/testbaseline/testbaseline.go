// Package testbaseline names the commits a test of the `basebuild` tag compares this build with.
// Each commit is the one an environment variable names, and only that one: no test works it out
// from the repository itself. The run, which knows which branch the work lands on, names each.
//
// BASELINE_SHA (Variable) names the commit this build is compared with. Work done on a branch that
// lands on main compares with `git merge-base origin/main HEAD`. A child stacked on another branch
// compares with that branch's head, and the fork point with main would hold none of the routes,
// tables or rows its parent added, so a child that deleted one of them would pass.
//
// MAIN_BASELINE_SHA (MainVariable) names a second commit, main's build, for a test that serves a
// build of main beside the build BASELINE_SHA names and this one, as a roll across both releases
// serves them (cmd/dispatch's TestALensIsStaleOnceAnotherRowStandsAtItsDocumentsAddress).
//
// It is an ordinary package rather than a _test.go file because cmd/dispatch is package main and
// can import no other package's test helpers, the reason packages/envoy/internal/testtmp gives
// for itself.
package testbaseline

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const (
	// Variable is the environment variable that names the commit this build is compared with.
	Variable = "BASELINE_SHA"
	// MainVariable is the environment variable that names the commit of main's build.
	MainVariable = "MAIN_BASELINE_SHA"
)

// Commit answers the full id of the commit BASELINE_SHA names (commitOf).
func Commit(t testing.TB) string {
	t.Helper()
	return commitOf(t, Variable, "name the commit this build is compared with. "+
		"For an ordinary main-targeted comparison, use "+Variable+"=$(git merge-base origin/main HEAD). "+
		"For a child stacked on another branch, use that branch's head. "+
		"For a historical comparison, use the fixed commit named by the calling test's run command")
}

// MainCommit answers the full id of the commit MAIN_BASELINE_SHA names (commitOf).
func MainCommit(t testing.TB) string {
	t.Helper()
	return commitOf(t, MainVariable, "name the commit of main's build that the run command in the "+
		"calling test's file sets "+MainVariable+" to")
}

// commitOf answers the full id of the commit the environment variable variable names. It fails
// the test at once when the variable is unset or empty, naming the variable and telling the run
// what advice says to name, and when git cannot read the commit, as in a shallow clone that does
// not hold it. It runs git in the checkout's directory of the running test's package
// (testcheckout.Dir): under go test that is the test's working directory, and under Bazel the
// checkout the runfiles' .bazelversion links to, since the runfiles tree the test runs in is in no
// repository.
func commitOf(t testing.TB, variable, advice string) string {
	t.Helper()
	named := strings.TrimSpace(os.Getenv(variable))
	if named == "" {
		t.Fatalf("%s is unset: %s", variable, advice)
	}
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", named+"^{commit}")
	cmd.Dir = testcheckout.Dir(t)
	out, err := cmd.Output()
	commit := strings.TrimSpace(string(out))
	if err != nil || commit == "" {
		t.Fatalf("%s=%s names no commit this checkout holds (git rev-parse --verify: %v)", variable, named, err)
	}
	return commit
}

// Git runs git in dir and returns its stdout with surrounding whitespace removed.
// If git fails, Git fails the test.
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
