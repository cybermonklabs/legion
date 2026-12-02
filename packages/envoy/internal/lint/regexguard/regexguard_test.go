package regexguard_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/regexguard"
)

// The rule of the deleted TestEveryPatternOfTheRulesIsBuiltThroughTheGuard, with each plant of its
// control: a function of regexp that takes a pattern used outside wordRegexp is reported (the
// plant nameWord's MustCompile beside the guard, Compile and MustCompilePOSIX through another name
// of the package, MatchString, Match, CompilePOSIX, MatchReader taken as a value, and Compile in a
// method of the guard's name), and so is a dot import of regexp; the guard's own MustCompile, a
// pattern built through the guard, QuoteMeta, a test file and another package are not.
func TestAPatternBuiltOutsideTheGuardIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), regexguard.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/specform",
		"github.com/sjawhar/envoy/internal/dispatch/other")
}

// A wordRegexp that builds no pattern is reported at its declaration, and a package with no
// wordRegexp at its package clause: the rule then reads no guard.
func TestAGuardThatBuildsNoPatternIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"noguard", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), regexguard.Analyzer,
			"github.com/sjawhar/envoy/internal/dispatch/specform")
	}
}
