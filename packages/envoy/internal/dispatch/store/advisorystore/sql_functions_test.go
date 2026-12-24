package advisorystore

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/advisorylocks"
)

// TestTheAdvisoryLocksAnalyzerListsEachSQLFunction requires advisorylocks.SQLFunctions to name each
// SQL function the registry's SQLFunctions names. The code-rule analyzer advisorylocks refuses,
// outside the registry, a call of each SQL function of its list as it refuses a pg_advisory call,
// since such a call takes its lock untimed and unrecorded; go vet gives it no file of this
// package, so it reads the names from its own list, and a call of a function missing there passes
// it: a migration's lock function added to SQLFunctions fails here until the analyzer lists it too.
func TestTheAdvisoryLocksAnalyzerListsEachSQLFunction(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(SQLFunctions)) {
		if !slices.Contains(advisorylocks.SQLFunctions, name) {
			t.Errorf("advisorylocks.SQLFunctions does not name %s, which the registry's SQLFunctions names, so the analyzer passes a call of it outside the registry", name)
		}
	}
}
