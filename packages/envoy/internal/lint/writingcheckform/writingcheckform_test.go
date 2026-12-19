package writingcheckform_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/writingcheckform"
)

// apiPackage is the package of the uploads and the marks.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A form value the upload reads that the map does not mark (the plant, made_up) is reported where
// it is read, and so is one whose mark the rule cannot read, at the mark too; a field a /api/v2
// upload row declares that the map does not mark, at the row; a value the map marks against the
// JSON upload's member, at its mark; and a value the map marks that nothing reads or declares, at
// its mark. What the rule leaves is not: a value read by each method of the request, by the JSON
// field reader instantiated and by a key of the form's values, a literal or a constant; a name
// read through a variable; a field promoted from an embedded struct, one json leaves out and an
// unexported one; a JSON body's fields; and marks written as a literal, a variable, a constant
// expression and a call of a function that returns one.
func TestAnUnmarkedFormValueIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), writingcheckform.Analyzer, apiPackage)
}

// What the rule must see and does not is reported, so it cannot pass by seeing nothing: a reader
// api does not declare and a table with no upload row at api's first package clause, a value of
// writingcheckform.Seen the upload does not read at the upload, a registry with no entry for the
// JSON upload at the registry, and a value of writingcheckform.Prose the map marks not prose at its
// mark, or marks not at all at the map.
func TestWhatTheRuleCannotSeeIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), writingcheckform.Analyzer, apiPackage)
}
