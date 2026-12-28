package docstest

import (
	"bytes"
	"fmt"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The history HistoryBelowDecodeCap stores must be the history every version written through
// pmdoc.Update stores: the same items, the same clocks, the same deletions, a new block ID in each
// changed paragraph, and so the same count of items and the same place below the cap. Both ways
// draw block IDs from one counter; pmdoc.ParseForWrite draws more IDs than it keeps, so the two
// histories are compared with each block ID renamed by the order of its first use. A cap of
// 200,000 items takes 23 versions, 21 of them written by editLetters in place of pmdoc.Update.
//
//nolint:paralleltest // it sets pmdoc's block ID generator, which the whole test binary shares.
func TestHistoryBelowDecodeCapStoresWhatPmdocUpdateWrites(t *testing.T) {
	const capItems = 200_000
	for _, lead := range []string{"Kept paragraph.", "Kept paragraph.\n\nEditable paragraph."} {
		t.Run(lead, func(t *testing.T) {
			history := func(later laterVersions) []byte {
				t.Helper()
				mint := countedBlockIDs()
				pmdoc.SetBlockIDGenerator(mint)
				defer pmdoc.SetBlockIDGenerator(nil)
				return historyBelowDecodeCap(t, lead, capItems, later, mint)
			}
			want := history(writeEachVersion)
			got := history(editLetters)
			if wantItems, gotItems := updateItems(t, want), updateItems(t, got); gotItems != wantItems {
				t.Fatalf("the history holds %d items, want the %d items of every version written through pmdoc.Update", gotItems, wantItems)
			}
			if got, want := renamedBlockIDs(got), renamedBlockIDs(want); !bytes.Equal(got, want) {
				at := 0
				for at < len(got) && got[at] == want[at] {
					at++
				}
				t.Fatalf("the history differs from every version written through pmdoc.Update at byte %d of %d (block IDs renamed by first use):\n got %q\nwant %q",
					at, len(want), got[max(0, at-40):min(len(got), at+40)], want[max(0, at-40):min(len(want), at+40)])
			}
			t.Logf("%d items in %d bytes, the same as every version written through pmdoc.Update", updateItems(t, got), len(got))
		})
	}
}

func countedBlockIDs() func() string {
	minted := 0
	return func() string {
		minted++
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", minted)
	}
}

var countedBlockID = regexp.MustCompile(`00000000-0000-4000-8000-[0-9]{12}`)

// renamedBlockIDs answers history with each counted block ID replaced by the order of its first
// use, in as many bytes.
func renamedBlockIDs(history []byte) []byte {
	order := make(map[string]int)
	return countedBlockID.ReplaceAllFunc(history, func(id []byte) []byte {
		rank, seen := order[string(id)]
		if !seen {
			rank = len(order) + 1
			order[string(id)] = rank
		}
		return fmt.Appendf(nil, "%036d", rank)
	})
}
