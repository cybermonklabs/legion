package fencewriter_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/fencewriter"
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
