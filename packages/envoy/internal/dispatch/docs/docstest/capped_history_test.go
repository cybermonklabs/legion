package docstest

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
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
				at := firstDifference(got, want)
				t.Fatalf("the history differs from every version written through pmdoc.Update at byte %d of %d (block IDs renamed by first use):\n got %q\nwant %q",
					at, len(want), got[max(0, at-40):min(len(got), at+40)], want[max(0, at-40):min(len(want), at+40)])
			}
			t.Logf("%d items in %d bytes, the same as every version written through pmdoc.Update", updateItems(t, got), len(got))
		})
	}
}

// The comparison must tell a malformed block ID from a counted one, and must say where a history
// with trailing bytes differs without reading past the shorter history.
func TestTheHistoryComparisonTellsAMalformedBlockIDAndTrailingBytesApart(t *testing.T) {
	t.Parallel()
	counted := []byte(`"blockId":"` + countedBlockIDs()() + `"`)
	malformed := []byte(`"blockId":"` + fmt.Sprintf("%036d", 1) + `"`)
	if bytes.Equal(renamedBlockIDs(malformed), renamedBlockIDs(counted)) {
		t.Errorf("the malformed block ID in %q reads as the counted block ID in %q", malformed, counted)
	}
	if at := firstDifference(append(slices.Clone(counted), 0), counted); at != len(counted) {
		t.Errorf("a history with one trailing byte differs at byte %d, want %d", at, len(counted))
	}
}

// countedBlockIDForm is the form of each block ID countedBlockIDs mints, with its count.
const countedBlockIDForm = "00000000-0000-4000-8000-%012d"

func countedBlockIDs() func() string {
	minted := 0
	return func() string {
		minted++
		return fmt.Sprintf(countedBlockIDForm, minted)
	}
}

var countedBlockID = regexp.MustCompile(`00000000-0000-4000-8000-[0-9]{12}`)

// renamedBlockIDs answers history with each counted block ID replaced by the counted block ID
// whose count is the order of its first use. Each new name has the counted form, so bytes the
// pattern does not match, such as a block ID written as its 36-digit rank, cannot read as one.
func renamedBlockIDs(history []byte) []byte {
	order := make(map[string]int)
	return countedBlockID.ReplaceAllFunc(history, func(id []byte) []byte {
		rank, seen := order[string(id)]
		if !seen {
			rank = len(order) + 1
			order[string(id)] = rank
		}
		return fmt.Appendf(nil, countedBlockIDForm, rank)
	})
}

// firstDifference answers the index of the first byte at which got and want differ, or the length
// of the shorter one when the other begins with it.
func firstDifference(got, want []byte) int {
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	return at
}
