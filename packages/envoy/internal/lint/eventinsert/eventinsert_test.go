package eventinsert_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/eventinsert"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// An insert of a row of events outside the files of eventinsert.Writers is reported: in a constant
// (the plant), in any case and whitespace, built from a constant, from another package's variable,
// ending at the table's name, and around a call whose literals fill the gap. Each writer's
// inserts, a test file's, another table's, one into a table that events. qualifies (the ClickHouse
// event store's) and a read are not.
func TestAnInsertOutsideTheBrokerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), eventinsert.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest",
		"github.com/sjawhar/envoy/internal/dispatch/model")
}

// A writer holding another number of inserts than its entry says, a writer whose file is gone,
// and a writer whose one insert is built around a value the fold cannot resolve, so the fold sees
// none, are each reported at the package clause of its package.
func TestAWriterOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "counts"), eventinsert.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest")
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unseen"), eventinsert.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/events")
}

// Each file eventinsert.Writers names is a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than leaving the rule a writer it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range eventinsert.Writers {
		linttest.RequireFiles(t, "eventinsert.Writers", path)
	}
}
