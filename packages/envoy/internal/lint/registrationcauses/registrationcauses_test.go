package registrationcauses_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/registrationcauses"
)

const listener = "github.com/sjawhar/envoy/cmd/listener"

// A listener whose every registrationRefusal constant is an element of registrationRefusalCauses,
// and whose refusals name causes by those constants, by a variable holding one, or by a literal of
// a listed value, is not reported. Controls: a package constant and a function-local constant left
// out of the list (and that local constant's use), an untyped local constant of no listed value
// handed to the writer, an element of the list that is no constant, one that repeats a value, one
// that holds other, both kinds of cause in a file whose //line directive names a test file, each at its own line of the
// file on disk, a
// literal cause of no listed value, a conversion of a value that is no constant, a += onto a cause
// and a sum with a converted value are each reported, as their want says.
func TestEachCauseOutsideTheListIsReported(t *testing.T) {
	t.Parallel()
	for _, listenerCase := range []string{"clean", "causes"} {
		t.Run(listenerCase, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, filepath.Join(analysistest.TestData(), listenerCase), registrationcauses.Analyzer, listener)
		})
	}
}
