package advisorystore

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/advisorylocks"
)

// TestTheAdvisoryLocksAnalyzerListsEachSQLFunction holds advisorylocks.SQLFunctions to
// SQLFunctions. The code-rule analyzer advisorylocks refuses, outside the registry, a call of each
// SQL function of its list as it refuses a pg_advisory call, since such a call takes its lock
// untimed and unrecorded; go vet gives it no file of this package, so it reads the names from its
// list, which must be every SQL function a row of the registry lists: a migration's lock function
// added to SQLFunctions fails here until the analyzer lists it too.
func TestTheAdvisoryLocksAnalyzerListsEachSQLFunction(t *testing.T) {
	t.Parallel()
	registered := slices.Sorted(maps.Keys(SQLFunctions))
	if listed := advisorylocks.SQLFunctions; !slices.Equal(registered, listed) {
		t.Errorf("advisorylocks.SQLFunctions is %q, and the registry's SQLFunctions names %q: list each name the registry names, sorted, once", listed, registered)
	}
}
