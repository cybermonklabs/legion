package lockorderdoc_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/lockorderdoc"
)

// apiPackage is the package whose comment holds the order.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// The rule of requireTheWrittenLockOrder, the source-reading part of the deleted half of
// TestEveryStoreWriteTakesOneLockOrder: a clause the doc comment of (*server).markInboxReadThreads
// does not hold (the plant, which says the clause on appending a tuple another way) is reported at
// the declaration; the clauses it holds, wrapped over lines and in another case, and a method of
// another type of the same name are not.
func TestAClauseTheCommentDoesNotStateIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), lockorderdoc.Analyzer, apiPackage)
}

// A package api whose inbox_read.go declares no markInboxReadThreads of *server is reported at that
// file's package clause, and one with no inbox_read.go at its first file's.
func TestAGoneDeclarationIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nodeclaration"), lockorderdoc.Analyzer, apiPackage)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nofile"), lockorderdoc.Analyzer, apiPackage)
}
