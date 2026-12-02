package punctdoc_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/punctdoc"
)

// The rule of the deleted TestThePlainPunctuationIsWhatItsDocCommentLists: a constant whose
// doc comment's Runes: line lists other runes than it holds (the plant, `_` added to the
// constant) is reported at its name; a test file's constant is not read.
func TestAPunctuationItsDocCommentDoesNotListIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), punctdoc.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

// A constant whose last Runes: line lists its set passes; one whose doc comment has no Runes:
// line is reported at its name; a package whose results.go is gone, and one whose results.go no
// longer declares the constant, are reported at the package clause of their first file.
func TestEachOtherFormOfTheCommentIsJudged(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"matching", "norunes", "gone", "nodecl"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), punctdoc.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
	}
}
