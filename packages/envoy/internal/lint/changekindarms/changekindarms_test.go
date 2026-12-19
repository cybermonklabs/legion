package changekindarms_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/changekindarms"
)

// The packages the rule reads: api's classifiers, and delivery's kinds, whose pass reports nothing.
var packages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/delivery",
}

// A kind of change no arm names
// is reported at touchedBy (ChangeKindIssueFilings, whose arm the plant removed; a
// kind named only in a switch nested in another statement, only in a switch on another field,
// only by a string literal of its value, or only by a classifier of the same name in another
// file); kinds touchedBy or touchedByDeliveryRow names in an arm of their own or in a shared arm,
// and a constant of delivery whose name is not a kind's, are not.
func TestAKindWithNoArmIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), changekindarms.Analyzer, packages...)
}

// A classifier file that has lost touchedBy has each kind no arm names reported at the package
// clause of api's first file, and a kind its plain function touchedByDeliveryRow names is not; a
// delivery package with no kind of change is reported at touchedBy.
func TestAGoneClassifierOrKindIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"notouchedby", "nokinds"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), changekindarms.Analyzer, packages...)
	}
}
