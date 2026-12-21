package changekinds_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/changekinds"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// deliveryPackage is the package the rule reads.
const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// A kind of change changeKinds does not name (ChangeKindPlanted) is reported, and so are a kind
// declared with an expression (a sum, another constant) and one with no value of its own, and an
// entry of the census that is a string literal, a constant of another name, a test file's
// constant or a variable; kinds the census names declared with a string literal, raw or in a spec
// of two, a constant of another name, a variable of a kind's name and a constant declared in a
// function are not.
func TestAKindTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), changekinds.Analyzer, deliveryPackage)
}

// A test pass with no census is reported at the package clause of delivery's first file, and a
// census that is no composite literal at its value.
func TestAGoneCensusIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "notliteral"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), changekinds.Analyzer, deliveryPackage)
	}
}
