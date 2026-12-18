package searchlabel_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/searchlabel"
)

const (
	apiPackage  = "github.com/sjawhar/envoy/internal/dispatch/api"
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
)

// A move is reported: the control's planted update across lines in capitals, an update of each
// table's owner column (with an alias, an as alias, only, a schema), one split between two
// constants, one outside any function, one beside an allowed writer in its file, and a set(...)
// call naming a guarded column. An allowed writer's move, an insert, an update of another column,
// a read, a column only another table's label reads, a column written after returning, a
// set(...) call of another column or of no literal and a test file's move are not.
func TestAMoveOfAnItemOrItsOwnerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), searchlabel.Analyzer, apiPackage, docsPackage)
}

// An entry of Allowed whose writer moves nothing any more is reported at its declaration.
func TestAnAllowedWriterThatMovesNothingIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), searchlabel.Analyzer, docsPackage)
}

// Each file Allowed names is a file of the module, so an entry whose file was moved or deleted
// fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for where := range searchlabel.Allowed {
		file, _, _ := strings.Cut(where, ": ")
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(file))); err != nil {
			t.Errorf("searchlabel.Allowed names %s, which is no file of the module: %v", where, err)
		}
	}
}
