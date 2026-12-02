package headcuts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headcuts"
)

// The rule of the deleted TestEveryHeadCutOfDispatchTextIsListed: a plain cut at a site Exempt
// does not list is reported (text.HeadRunes, the plant in refs.FirstLine among them;
// text.HeadWords in a function literal; contracts.OneLineSummary), and so is a listed site that
// makes no plain cut any more (its function cuts no head, its function is gone, its file is
// gone); a listed function, a listed method by its own name, the cut that keeps references whole,
// a cut a comment names, one outside a function's body, one through another name of the package,
// a test file's and a package's outside internal/dispatch are not.
func TestAPlainCutOffTheListIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), headcuts.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/refs",
		"github.com/sjawhar/envoy/internal/other")
}

// Each file headcuts.Exempt names is a file of the module under internal/dispatch, so an entry
// whose file was moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for key := range headcuts.Exempt {
		file, _, _ := strings.Cut(key, " ")
		if _, err := os.Stat(filepath.Join("..", "..", "dispatch", filepath.FromSlash(file))); err != nil {
			t.Errorf("headcuts.Exempt names %s, which is no file of the module under internal/dispatch: %v", key, err)
		}
	}
}
