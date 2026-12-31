//go:build testhooks

package going_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

var goingOwnReadName = regexp.MustCompile(`^read_[a-z]+(_[a-z]+)*$`)

func goingReadNameProblems(names []string, tools []toolspec.DispatchTool) []string {
	var problems []string
	for _, name := range names {
		switch {
		case strings.HasPrefix(name, "dispatch_"):
			found := false
			for _, tool := range tools {
				found = found || tool.Name == name
			}
			if !found {
				problems = append(problems, name+": the catalogue names a dispatch tool the generated specification does not hold")
			}
		case !goingOwnReadName.MatchString(name):
			problems = append(problems, name+": a read of the agent's own is named read_<words>, and this is neither that nor a dispatch tool")
		}
	}
	return problems
}

// TestEachReadOfTheCatalogueIsNamedWhereItIsAskedFor: each dispatch read of the catalogue is a
// tool of the generated specification. The control gives the same walk a name of each shape that
// is wrong and holds it to naming both.
func TestEachReadOfTheCatalogueIsNamedWhereItIsAskedFor(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, len(goingtools.AgentReads()))
	for _, read := range goingtools.AgentReads() {
		names = append(names, read.Name)
	}
	for _, problem := range goingReadNameProblems(names, toolspec.DispatchTools) {
		t.Error(problem)
	}

	t.Run("a name of neither shape", func(t *testing.T) {
		t.Parallel()
		problems := goingReadNameProblems([]string{"dispatch_dragons", "readDragons"}, toolspec.DispatchTools)
		if len(problems) != 2 {
			t.Fatalf("the walk reported %v for a dispatch tool that is in no specification and a read of no shape, want one problem each", problems)
		}
	})
}
