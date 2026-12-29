package notes

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// TestEveryNoteHoldsOnlyItsFrontMatter reads the checkout's architecture notes as the importer
// takes them (IsNote), splits each as Parse does, and fails on each note that holds prose after
// its front matter or whose front matter does not decode. A read of no note fails too.
func TestEveryNoteHoldsOnlyItsFrontMatter(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(testcheckout.In(t, "../../../../../.."), ".dispatch", "architecture")
	set, err := ReadSet(os.DirFS(dir), dir, IsNote)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	if len(set.Files) == 0 {
		t.Fatalf("%s holds no note (under Bazel, the target's //:dispatch_architecture data)", dir)
	}
	t.Logf("%s: %d notes", dir, len(set.Files))
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(set.Files)) {
		_, body, err := splitFrontMatter(set.Files[name])
		switch {
		case err != nil:
			problems = append(problems, name+": "+strings.Join(strings.Fields(err.Error()), " "))
		case strings.TrimSpace(body) != "":
			problems = append(problems, name+" has a body; a note has front matter only")
		}
	}
	if len(problems) > 0 {
		t.Errorf("%d of %d notes in %s:\n%s", len(problems), len(set.Files), dir, strings.Join(problems, "\n"))
	}
}
