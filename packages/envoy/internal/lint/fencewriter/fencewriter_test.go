package fencewriter_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/fencewriter"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A write of legion_fences under each name and shape a statement gives it, outside the writer's
// file (the plant in seedFence among them), and a pgx.Identifier naming the table there, are
// reported; the raise's one write and the writer's identifier, another table's name, a read, a
// test file and the rule's own pattern are not.
func TestAWriteOfTheFenceOutsideRaiseFenceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), fencewriter.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/legion")
}

// A writer that holds another number of writes than the rule's one, and a package whose writer's
// file is gone, are reported at the package clause.
func TestAWriterOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"counts", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), fencewriter.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/legion")
	}
}

// fencewriter.Writer is a file of the module, packages/envoy, so a writer that was moved or
// renamed fails here rather than leaving the rule a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequireFiles(t, "fencewriter.Writer", fencewriter.Writer)
}
