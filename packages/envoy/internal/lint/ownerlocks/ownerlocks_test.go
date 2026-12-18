package ownerlocks_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
)

// The rule's two prohibitions: a lock at the update level of issues, artifacts, projects or asks
// anywhere, an allowed site's included (the plant at handoff_bodies.go among them), and a row lock
// of any level on issues, artifacts or projects outside OwnerRowLockSites, through constants,
// another package's variable, a lock `of` an alias beside a joined owner table and the literals
// of an unresolved operand. A weaker lock of asks, an owner-row lock site's own locks, a test
// file's, another table's and the rule's own pattern are not reported.
func TestARefusedLockOfAnOwnerRowIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), ownerlocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/store")
}

// Each file ownerlocks.OwnerRowLockSites names is a file of the module, packages/envoy, so an
// entry whose file was moved or deleted fails here rather than allowing a site that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range ownerlocks.OwnerRowLockSites {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(path))); err != nil {
			t.Errorf("ownerlocks.OwnerRowLockSites names %s, which is no file of the module: %v", path, err)
		}
	}
}
