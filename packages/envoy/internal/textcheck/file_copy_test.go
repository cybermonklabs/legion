package textcheck

//ci:reads packages/envoy/** TestEveryCreatedDatabaseIsAFileCopy walks every .go file under packages/envoy (../.., infra included)

import (
	"testing"

	"github.com/sjawhar/envoy/sourcecheck"
)

// Every database a Go file of this module creates is a copy of its source's files
// (docs/testing.md, "A database a Go test creates"), infra included.
// sourcecheck.CheckFileCopies says what it reads and how it fails.
func TestEveryCreatedDatabaseIsAFileCopy(t *testing.T) {
	t.Parallel()
	sourcecheck.CheckFileCopies(t, "../..")
}
