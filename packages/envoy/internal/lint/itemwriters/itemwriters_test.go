package itemwriters_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/itemwriters"
)

// A function the census does not name that writes an item row (the plant in readHandoffBodies, a
// constant it runs, a write in a common table expression, the block-state row of an ask, of a
// message and of a comment alone) or a table the rule cannot read (one a format verb fills, one a
// runtime value fills, and a batch label built the same way) is reported, and so is each of those
// writes with its table qualified by ONLY, a schema, a quoted schema or a format verb
// (qualifiedWrite); the census's writers, a method by its own name, a function literal in its
// function, a declaration outside any function, another table, a read, an update in a message, a
// test file, the rule's own pattern, and a read of or another verb on a qualified table are not.
// In store, a CursorFill on a table itemwriters.CursorFillTables does not declare (a literal, a
// nested slice's element, an array's keyed element), or whose table is no string literal or
// missing, is reported; one on each declared table, by value, by pointer, as a slice's element and
// as a map's value, and a literal of another type are not.
func TestAWriterOfAnItemRowOffTheCensusIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), itemwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/store")
}

// An entry whose function writes no item row is reported at the function's declaration, one whose
// function is gone at its file's package clause, and one whose file is gone at the package clause
// of the package that held it; a table of itemwriters.CursorFillTables no CursorFill declares is
// reported at store's package clause.
func TestAnEntryThatAnswersNoWriterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), itemwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/graphcensus",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/pgmigrate")
}

// Each file itemwriters.ItemRowWriters names is a file of the module, packages/envoy, so an entry
// whose file was moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range itemwriters.ItemRowWriters {
		linttest.RequireFiles(t, "itemwriters.ItemRowWriters", path)
	}
}
