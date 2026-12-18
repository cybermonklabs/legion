package indexwriters_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/indexwriters"
)

// A function that writes a projected table or the store and that IndexPasses does not name is
// reported, with the sides of a projection it reads (the plant plantedIndexWrite; a repair that
// reads the store; a call of the store's writer; a method that calls it, keyed by its own name; a
// writer of the store passed on as a value, or named through another name of its package; a
// constant a function runs; a write in another case over a line break; a function literal a
// package-level variable holds; a writer named outside any function; a statement of the store's
// own package; a command's statement), and so is a key that names no writer any more (its function
// writes nothing, its function is gone, its file is gone). The listed passes (one of them two
// names declared with one value, keyed by both), a method of a writer's name, a function of the
// store's package its writers' list leaves out, a read, another table whose name starts the same
// way, a comment, a declaration outside any function, a test file, a package outside
// internal/dispatch and cmd and the rule's own pattern are not.
func TestAnUnlistedIndexPassIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), indexwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/cmd/seedmore",
		"github.com/sjawhar/envoy/internal/other")
}

// moduleFile is the file a key names: under internal/dispatch where it is there, and from the
// module otherwise.
func moduleFile(name string) string {
	under := filepath.Join("..", "..", "dispatch", filepath.FromSlash(name))
	if _, err := os.Stat(under); err == nil {
		return under
	}
	return filepath.Join("..", "..", "..", filepath.FromSlash(name))
}

// Each key of indexwriters.IndexPasses names a file of the module, so a key whose file was moved
// or deleted fails here rather than in the pass of a package that is gone. It reads names, never
// content.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for key := range indexwriters.IndexPasses {
		file, _, _ := strings.Cut(key, "#")
		if _, err := os.Stat(moduleFile(file)); err != nil {
			t.Errorf("indexwriters.IndexPasses names %s, whose file is no file of the module: %v", key, err)
		}
	}
}
