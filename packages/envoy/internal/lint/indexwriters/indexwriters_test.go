package indexwriters_test

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/indexwriters"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A pass that writes a projected table or the store and that IndexPasses does not name is
// reported, with the sides of a projection it reads (the plant plantedIndexWrite; a repair that
// reads the store; a call of the store's writer; a method that calls it, keyed by its own name; a
// writer of the store passed on as a value, or named through another name of its package; a
// constant a function runs; a write in another case over a line break; a function literal a
// package-level variable holds; a slice literal of statements a function runs through a range,
// keyed by the variable's name; a writer named outside any function; a statement of the store's
// own package; a command's statement), and so is a key that names no writer any more (its function
// writes nothing, its function is gone, its file is gone). The listed passes (one of them two
// names declared with one value, keyed by both, and one a map literal of statements a function
// runs through an index), a method of a writer's name, a function of the store's package its
// writers' list leaves out, a read, another table whose name starts the same way, a comment, a
// constant outside any function, a test file, a package outside internal/dispatch and cmd, the
// rule's own pattern, and a writer a capability judge names at call time (ruleAtCallOf's rule,
// which it never runs, beside the same writer handed to another function, which is reported) are
// not.
func TestAnUnlistedIndexPassIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), indexwriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/cmd/seedmore",
		"github.com/sjawhar/envoy/internal/other")
}

// Each key of indexwriters.IndexPasses names a file of the module, so a key whose file was moved
// or deleted fails here rather than in the pass of a package that is gone. It reads names, never
// content.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for key := range indexwriters.IndexPasses {
		file, _, _ := strings.Cut(key, "#")
		linttest.RequireFiles(t, fmt.Sprintf("the key %q of indexwriters.IndexPasses", key), linttest.DispatchOrModule(file))
	}
}
