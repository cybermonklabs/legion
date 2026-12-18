package advisorylocks_test

import (
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/advisorylocks"
)

// An advisory lock spelled outside the registry is reported: the plant, a pg_advisory_xact_lock in
// an SQL string of an api handler, at the match's own line; a lock function named in a
// fmt.Sprintf argument; a literal joined to a constant; the owner lock's function; its fleet
// function in a dispatch command, in upper case with a space before its parenthesis; the change
// log's trigger function and its drain; a builtin in another case; and a lock that test support
// (storetest's non-test file) takes by hand. A comment, a test file, the registry's own source
// and a command outside the server (cmd/dispatch-seed) are not.
func TestAnAdvisoryLockOutsideTheRegistryIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), advisorylocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore",
		"github.com/sjawhar/envoy/internal/dispatch/store/storetest")
}

// A call of each SQL function that takes an advisory lock (advisorylocks.SQLFunctions) spells an
// advisory lock, as a pg_advisory call does: a handler's call of one takes its lock untimed and
// unrecorded. The list is sorted, with each name once, as the registry's test reads it.
func TestACallOfEachLockTakingSQLFunctionSpellsALock(t *testing.T) {
	t.Parallel()
	if !slices.IsSorted(advisorylocks.SQLFunctions) || len(slices.Compact(slices.Clone(advisorylocks.SQLFunctions))) != len(advisorylocks.SQLFunctions) {
		t.Errorf("advisorylocks.SQLFunctions is not sorted with each name once: %q", advisorylocks.SQLFunctions)
	}
	for _, name := range advisorylocks.SQLFunctions {
		if statement := "select public." + name + "()"; !advisorylocks.Spells(statement) {
			t.Errorf("%q, a call of %s, which takes an advisory lock, spells no lock", statement, name)
		}
	}
	if statement := "select public.priority_members_locked()"; advisorylocks.Spells(statement) {
		t.Errorf("%q, a call of a function whose name only starts as a lock function's, spells a lock", statement)
	}
}
