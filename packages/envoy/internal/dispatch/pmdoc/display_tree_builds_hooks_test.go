//go:build testhooks

package pmdoc

import (
	"fmt"
	"sync/atomic"
	"testing"
)

//nolint:paralleltest // it reads DisplayTreeBuilds, the whole process's count of display trees built, which a parallel test's read would add to.
func TestDisplayTreeBuildsCountsTheReadsAndNotTheSnippets(t *testing.T) {
	markdown := fmt.Sprintf("A line counted by the display tree build counter and read nowhere else, run %d.\n",
		displayTreeBuildsRuns.Add(1))
	before := DisplayTreeBuilds()
	DisplayJSONWithout(markdown, DisplayLatest, nil)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a text no cache held was built %d times, want 1", built)
	}
	DisplayJSONWithout(markdown, DisplayLatest, nil)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a second read of one text left the count at %d builds, want 1", built)
	}
	DisplaySnippetJSON("A snippet of the same kind of line", "\uE000", "\uE001", DisplayLatest)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a snippet left the count at %d builds, want the 1 the text cost", built)
	}
}

var displayTreeBuildsRuns atomic.Int64
