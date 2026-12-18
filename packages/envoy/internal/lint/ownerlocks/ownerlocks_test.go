package ownerlocks_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
)

// The rule's two prohibitions: a lock at the update level of issues, artifacts, projects or asks
// anywhere, an allowed site's included (the plant at handoff_bodies.go among them), and a row lock
// of any level on issues, artifacts or projects outside OwnerRowLockSites, through constants,
// another package's variable, a lock `of` an alias beside a joined owner table, the literals of an
// unresolved operand, the events package's lockEventOwner, whose owner-row lock is the store's
// QueueOwnerRow's, and a package whose path starts as internal/lint does but is not under it
// (internal/linter). A weaker lock of asks, an owner-row lock site's own locks (QueueOwnerRow's
// among them), a test file's,
// another table's, the rule's own pattern and a package under internal/lint, which Excluded names,
// are not reported.
func TestARefusedLockOfAnOwnerRowIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), ownerlocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/lint/lockrule",
		"github.com/sjawhar/envoy/internal/linter")
}

// Each file ownerlocks.OwnerRowLockSites names is a file of the module, packages/envoy, so an
// entry whose file was moved or deleted fails here rather than allowing a site that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range ownerlocks.OwnerRowLockSites {
		linttest.RequireFiles(t, "ownerlocks.OwnerRowLockSites", path)
	}
}

// Each package Excluded names is a package of the module with a non-test Go file, so an entry for
// a package that was moved or deleted fails here.
func TestEveryExcludedPackageIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range ownerlocks.Excluded {
		linttest.RequirePackages(t, path)
	}
}
