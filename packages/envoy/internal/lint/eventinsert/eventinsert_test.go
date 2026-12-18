package eventinsert_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/eventinsert"
)

// An insert of a row of events outside the two writers is reported: in a constant (the plant), in
// any case and whitespace, built from a constant, from another package's variable, and around a
// call whose literals fill the gap. Each writer's one insert, a test file's, another table's and a
// read are not.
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
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(path))); err != nil {
			t.Errorf("eventinsert.Writers names %s, which is no file of the module: %v", path, err)
		}
	}
}
