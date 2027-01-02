//go:build testhooks

package pmdoc

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestTheSearchsPoolsAndBoundsKeepTheAnswerOfEachStandInRow(t *testing.T) {
	t.Parallel()
	for _, test := range standInRows {
		if test.noBlocks {
			continue
		}
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			live, err := Parse(test.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
			for block, path := range blockPaths(live) {
				if slices.Contains(test.outside, path) {
					block.Attrs.carried = carriedAttrs{"outside": "a browser's value"}
				}
			}
			unstamped, err := parseUnstamped(test.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}
			compared := stripAnchorMarksShared(live)
			comparedNext := stripAnchorMarksShared(unstamped)
			written := writtenBlockIDs(unstamped)
			if failure, _ := theWholeSearchAgrees(compared, comparedNext, written, alignForTest(compared, comparedNext, written, alignBudget)); failure != "" {
				t.Errorf("the search's pools and bounds change its answer: %s", failure)
			}
		})
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestTheStandInsOfAnUploadGrowWithTheBlocksAMovePassesNotTheirSquare(t *testing.T) {
	allocated := func(moved int) uint64 {
		var liveText, nextText strings.Builder
		liveText.WriteString("Same words.\n\nSame words.\n\n")
		nextText.WriteString("Same words.\n\nMoved words.\n\nSame words.\n\n")
		for at := range moved {
			fmt.Fprintf(&liveText, "Unique words %d.\n\n", at)
			fmt.Fprintf(&nextText, "Unique words %d.\n\n", at)
		}
		liveText.WriteString("Moved words.\n\nSame words.\n\nSame words.\n")
		nextText.WriteString("Same words.\n\nSame words.\n")
		live, err := Parse(liveText.String())
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseUnstamped(nextText.String(), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := alignForTest(live, next, nil, alignBudget)
		runtime.ReadMemStats(&after)
		if got.fellBack {
			t.Fatalf("the upload of %d moved-past paragraphs fell back, having charged %d", moved, got.charged)
		}
		for at, held := range live.Children[2 : 3+moved] {
			want := next.Children[3+at]
			if at == moved {
				want = next.Children[1]
			}
			if pair, ok := got.pairs[held]; !ok || pair.next != want || !pair.standsIn {
				t.Fatalf("live %q does not stand in for its uploaded copy", held.Children[0].Text)
			}
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	small, large := allocated(1_000), allocated(4_000)
	t.Logf("the pairing allocates %d bytes for 1,000 crossed paragraphs and %d for 4,000", small, large)
	if large > 8*small {
		t.Errorf("the pairing allocates %d bytes for 4,000 crossed paragraphs and %d for 1,000, want it to grow with their count, not its square", large, small)
	}
}
