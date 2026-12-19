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
// another package's variable, a lock `of` an alias beside a joined owner table and the literals
// of an unresolved operand. A clause is matched against the query level it locks (levels.go): a
// WITH query or a subquery that locks an owner table is reported, and so is a clause outside every
// parenthesis with an owner table anywhere in the statement, and any clause of a statement whose
// parentheses or quotes a literal or a splice leaves unpaired; owed rows locked in one WITH query
// beside issues joined in another, as embedqueue's claimOwedStatement reads them, are not. A
// weaker lock of asks, an owner-row lock site's own locks (the four levels of ownerlock.go among
// them), a test file's, another table's and the rule's own pattern are not reported.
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
		linttest.RequireFiles(t, "ownerlocks.OwnerRowLockSites", path)
	}
}
