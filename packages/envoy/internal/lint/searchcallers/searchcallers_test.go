package searchcallers_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/searchcallers"
)

// apiPackage is the package the rule reads.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A declaration that names runSearch and that searchEntryPoints does not name is reported at its
// first such selector (the method plantedSearch, a plain function calling it twice, a method
// expression outside every function, and a function that selects another type's runSearch), and
// so are a name of the census that calls runSearch nowhere (one whose declaration is gone, one
// whose declaration names runSearch only in a comment) and a key the rule cannot read; entry
// points the census names, calling runSearch, calling it in a function literal or taking it as a
// method value, an identifier runSearch outside a selector and a test file's call are not.
func TestACallerTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), searchcallers.Analyzer, apiPackage)
}

// A test pass with no census is reported at the package clause of api's first file, a package
// whose source names runSearch nowhere at runSearch's declaration (its census's names each stale),
// and a census that is no composite literal at its value.
func TestAGoneCensusOrCallerIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "nocaller", "notliteral"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), searchcallers.Analyzer, apiPackage)
	}
}
