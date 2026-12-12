// Package writerscan holds the tests that read the Dispatch tree's source to hold its writers to
// their rules. Every pass that writes document_blocks, block_refs, comments, graph_nodes or
// graph_tuples is in a register that says what it reads, so a repair cannot pass unnoticed
// (TestEveryStoreWriterSaysWhatItReads). Only the block index's fence,
// refs.BlockIndexing.queueStand, writes a revision into document_block_versions
// (TestOnlyTheFenceWritesARevisionIntoTheOwedRow). No writer R23 reads as outside the fence
// compares a revision (TestNoWriterOutsideTheFenceTestsARevision).
//
// It is a package of its own because its tests read every non-test Go file of internal/dispatch
// and of the module's commands. So they run in the envoy-go job, which a change to any of those
// files selects, and not in internal/dispatch/docs, whose race job a change selects only inside
// the docs package's import closure.
package writerscan

//ci:reads packages/envoy/internal/dispatch/**/*.go !**/*_test.go dispatchSourceFiles walks .. (internal/dispatch) and TestEveryStoreWriterSaysWhatItReads and TestOnlyTheFenceWritesARevisionIntoTheOwedRow read every .go file it finds but the test files; TestNoWriterOutsideTheFenceTestsARevision reads ../refs/item_blocks.go
//ci:reads packages/envoy/cmd/**/*.go !**/*_test.go dispatchSourceFiles walks ../../../cmd (the module's commands) and the same two tests read every .go file it finds but the test files

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// dispatchSourceFiles is every non-test Go file of the Dispatch tree and of the commands that
// write to it, read from this package's own directory.
func dispatchSourceFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, root := range []string{"..", "../../../cmd"} {
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(files) == 0 {
		t.Fatalf("the source read found no Go file; the tree is not where this test looks")
	}
	return files
}

// enclosingFunction is the `func` line above offset in a gofmt-clean file, which is the
// function a statement written there lives in.
func enclosingFunction(text string, offset int) string {
	if offset < 0 {
		return ""
	}
	start := strings.LastIndex(text[:offset], "\nfunc ")
	if start < 0 {
		return ""
	}
	line := text[start+1:]
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	return line
}

// functionBody is the whole of the function a statement at offset lives in, from its `func`
// line to its closing brace, in a gofmt-clean file.
func functionBody(text string, offset int) string {
	start := strings.LastIndex(text[:offset], "\nfunc ") + 1
	end := strings.Index(text[offset:], "\n}\n")
	if end < 0 {
		return text[start:]
	}
	return text[start : offset+end]
}

// goLineComment matches a whole line of Go comment, which the tree writes its reasoning in: one
// of them spells out an update of a projected table in prose, and reading the prose as a
// statement would hold the tree to a pass nobody wrote.
var goLineComment = regexp.MustCompile(`(?m)^[ \t]*//.*$`)
