package advisorylocks_test

import (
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
// and a command outside the server (cmd/dispatch-seed) are not. A lock function's name that is itself
// a case label is not either, in the classifier's file alone: the same label in the store or in
// another package under store/internal is reported, and so is any other literal of the classifier.
func TestAnAdvisoryLockOutsideTheRegistryIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), advisorylocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore",
		"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass",
		"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlparse",
		"github.com/sjawhar/envoy/internal/dispatch/store/storetest")
}

// A call of each SQL function that takes an advisory lock (advisorylocks.SQLFunctions) spells an
// advisory lock, as a pg_advisory call does: a handler's call of one takes its lock untimed and
// unrecorded.
func TestACallOfEachLockTakingSQLFunctionSpellsALock(t *testing.T) {
	t.Parallel()
	for _, name := range advisorylocks.SQLFunctions {
		if statement := "select public." + name + "()"; !advisorylocks.Spells(statement) {
			t.Errorf("%q, a call of %s, which takes an advisory lock, spells no lock", statement, name)
		}
	}
	if statement := "select public.priority_members_locked()"; advisorylocks.Spells(statement) {
		t.Errorf("%q, a call of a function whose name only starts as a lock function's, spells a lock", statement)
	}
}
