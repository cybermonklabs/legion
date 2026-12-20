package revisionfence_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/revisionfence"
)

// refsPackage holds the fence and the writer outside it.
const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

// A statement that writes a revision into document_block_versions outside the fence is reported
// (the plant plantedFenceWrite; an insert whose column list names version, one with no column list,
// one whose column list does not close, one whose table has an alias, one whose conflict arm sets
// version, one whose list names version though its arm sets it null; an update's parenthesized
// target list that names version, one that does not close, an update with no set, an assignment
// with no value; one in another case over several lines; an assignment after an SQL comment; a
// package-level constant and the function that runs it; a command's statement), and so is a
// revision test in IndexOwedItemBlocks (a statement that names document_block_versions, a call of
// queueStand, a call of IndexBlocks). The fence's own statement, its queueing in queueStand, a
// statement written in queueStand itself, a name of it in refs or another package, a version set
// to null in a set or a conflict arm, a set or a conflict arm that names no version, a conflict arm
// that does nothing, a read, a test file, a package outside internal/dispatch and cmd, a comment,
// another table, a revision test in the fence's own pass and the rule's own pattern are not.
func TestARevisionWrittenOutsideTheFenceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), revisionfence.Analyzer,
		refsPackage,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/cmd/seed",
		"github.com/sjawhar/envoy/internal/other")
}

// A refs whose queueStand is gone, and whose item_blocks.go declares no IndexOwedItemBlocks, is
// reported at each file's package clause; a queueStand that queues no statement writing a revision
// at its declaration, and a refs with no item_blocks.go at its first file's package clause.
func TestAGoneFenceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), revisionfence.Analyzer, refsPackage)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unfenced"), revisionfence.Analyzer, refsPackage)
}
