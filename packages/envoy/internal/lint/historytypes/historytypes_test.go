package historytypes_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/historytypes"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// specgraphPackage is the package the rule reads.
const specgraphPackage = "github.com/sjawhar/envoy/internal/dispatch/specgraph"

// An exported History that libraryInputTypes does not name is reported (PlantedHistory, one by
// pointer that the list names only as a pointer, one that the list names only as a slice, one
// through an embedded History), and so is an entry the rule cannot read; a History the list names
// (by value, by pointer, through reflect.TypeOf), an input type that is no History, an unexported
// History, an interface, a type whose Changed only a test file declares, and a test file's History
// are not.
func TestAHistoryTheListDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), historytypes.Analyzer, specgraphPackage)
}

// A package where no type implements History is reported at History's declaration, and one with
// no History at its package clause: the rule then reads none.
func TestAPackageWithNoHistoryIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"none", "nohistory"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), historytypes.Analyzer, specgraphPackage)
	}
}
