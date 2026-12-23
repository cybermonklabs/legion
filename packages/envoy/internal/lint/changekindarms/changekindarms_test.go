package changekindarms_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/changekindarms"
)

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
