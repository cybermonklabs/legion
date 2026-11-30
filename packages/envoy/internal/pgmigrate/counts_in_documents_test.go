package pgmigrate

//ci:reads docs/site/src/content/docs/dispatch/running-dispatch.md internal/pgmigrate/counts_in_documents_test.go reads it: how long a migration waits for its lock, which that page states and pgmigrate.LockTimeout decides

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/docnumbers"
)

func TestTheDocumentsStateTheLockBoundThisPackageHolds(t *testing.T) {
	t.Parallel()
	const site = "docs/site/src/content/docs/dispatch/running-dispatch.md"
	docnumbers.Check(t, filepath.Join("..", "..", "..", ".."), []docnumbers.Stated{
		{File: site, Pattern: `Each migration waits at most ` + docnumbers.Number + ` seconds\s+for a lock`,
			Number: int(LockTimeout / time.Second),
			Says:   "how long a migration waits for its lock"},
	})
}
