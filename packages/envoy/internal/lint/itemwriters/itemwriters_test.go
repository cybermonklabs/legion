package itemwriters_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/itemwriters"
)

// The rule of the deleted TestEveryWriterOfAnItemRowIsOnTheOwnerLockCensus: a function the census
// does not name that writes an item row (the plant in readHandoffBodies, a constant it runs, a
// write in a common table expression) or a table the rule cannot read (one a format verb fills,
// one a runtime value fills, and a batch label built the same way) is reported; the census's
// writers, a method by its own name, a function literal in its function, a declaration outside
// any function, another table, a read, an update in a message, a test file and the rule's own
// pattern are not.
func TestAWriterOfAnItemRowOffTheCensusIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), itemwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/asks")
}

// An entry whose function writes no item row is reported at the function's declaration, one whose
// function is gone at its file's package clause, and one whose file is gone at the package clause
// of the package that held it.
func TestAnEntryThatAnswersNoWriterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), itemwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/graphcensus",
		"github.com/sjawhar/envoy/internal/pgmigrate")
}

// Each file itemwriters.ItemRowWriters names is a file of the module, packages/envoy, so an entry
// whose file was moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range itemwriters.ItemRowWriters {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(path))); err != nil {
			t.Errorf("itemwriters.ItemRowWriters names %s, which is no file of the module: %v", path, err)
		}
	}
}
