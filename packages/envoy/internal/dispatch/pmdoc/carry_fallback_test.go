package pmdoc

import (
	"maps"
	"strconv"
	"strings"
	"testing"
)

func TestAFallenBackPartCarriesIDsAsTheUpdatePairsItsChildren(t *testing.T) {
	t.Parallel()
	same := strings.Repeat("Same.\n\n", 16)
	copies := map[string]string{}
	for index := range 16 {
		copies[strconv.Itoa(index)] = strconv.Itoa(index + 1)
	}
	withCopies := func(more map[string]string) map[string]string {
		merged := maps.Clone(copies)
		maps.Copy(merged, more)
		return merged
	}
	for _, row := range []struct {
		name, live, upload string
		kept, fresh        []string
		ids, carried       map[string]string
		pageIDs            []string
		stands             map[string]string
	}{
		{
			name: "repeated paragraphs at both ends of the document, with the unique ones between them swapped: the certain ones stand in",
			live: "TBD.\n\nTBD.\n\nA.\n\nB.\n\nTBD.\n\nTBD.\n", upload: "TBD.\n\nTBD.\n\nB.\n\nA.\n\nTBD.\n\nTBD.\n",
			kept:   []string{"0", "1", "4", "5"},
			stands: map[string]string{"0": "0", "1": "1", "4": "4", "5": "5"},
		},
		{
			name: "a repeated paragraph around a changed one: each copy is certain and stands in",
			live: "TBD\n\nx\n\nTBD\n", upload: "TBD\n\ny\n\nTBD\n",
			kept:   []string{"0", "2"},
			stands: map[string]string{"0": "0", "2": "2"},
		},
		{
			name: "an unchanged named callout before a repeated paragraph around a changed one: the callout does not end the shared start, so each copy is certain and stands in",
			live: standInCallout("c", "Kept.") + "\nTBD\n\nx\n\nTBD\n", upload: standInCallout("c", "Kept.") + "\nTBD\n\ny\n\nTBD\n",
			kept:   []string{"0", "0/0", "1", "3"},
			stands: map[string]string{"0": "0", "0/0": "0/0", "1": "1", "3": "3"},
		},
		{
			name: "sixteen copies, other text and a list holding one more copy, a paragraph inserted before them: each copy is certain and stands in",
			live: same + "Other text.\n\n- Same.\n", upload: "New text.\n\n" + same + "Other text.\n\n- Same.\n",
			carried: withCopies(map[string]string{"16": "17", "17": "18", "17/0": "18/0", "17/0/0": "18/0/0"}),
			stands:  withCopies(map[string]string{"17/0/0": "18/0/0"}),
		},
		{
			name: "a list after a heading whose last item changes",
			live: "# H\n\n- TBD.\n- TBD.\n- x\n", upload: "# H\n\n- TBD.\n- TBD.\n- y\n",
			kept:  []string{"1", "1/0", "1/0/0", "1/1", "1/1/0", "1/2"},
			fresh: []string{"1/2/0"},
		},
		{
			name: "a repeated paragraph between two unique ones that swap",
			live: "TBD.\n\nX.\n\nTBD.\n\nY.\n\nTBD.\n", upload: "TBD.\n\nY.\n\nTBD.\n\nX.\n\nTBD.\n",
			kept: []string{"0", "2", "4"},
		},
		{
			name: "a repeated heading that a page named between two unique paragraphs that swap",
			live: "## TBD\n\nX.\n\n## TBD\n\nY.\n\n## TBD\n", upload: "## TBD\n\nY.\n\n## TBD\n\nX.\n\n## TBD\n",
			pageIDs: []string{"tbd", "tbd-2", "tbd-3"},
			kept:    []string{"0", "2", "4"},
		},
		{
			name: "a heading that a page named, whose words the upload holds twice: one of the two continues it",
			live: "# Plan\n", upload: "# Plan\n\n# Plan\n",
			pageIDs: []string{"plan"},
			kept:    []string{"0"},
			fresh:   []string{"1"},
		},
		{
			name: "a heading that a page named, whose block id the upload names on a callout: no heading continues it",
			live: "# Plan\n", upload: "# Plan\n\n:::callout{#named-elsewhere}\nNote.\n:::\n",
			ids:     map[string]string{"0": "named-elsewhere"},
			pageIDs: []string{"plan"},
			fresh:   []string{"0"},
		},
		{
			name: "two headings with one block id, each named by a page: the second takes a fresh block id and no page id",
			live: "# Plan\n\n# Steps\n", upload: "# Plan\n\n# Steps\n",
			ids:     map[string]string{"0": "same", "1": "same"},
			pageIDs: []string{"plan", "steps"},
			kept:    []string{"0"},
			fresh:   []string{"1"},
			stands:  map[string]string{"0": "0", "1": "1"},
		},
		{
			name: "a repeated paragraph whose id the store cannot hold is read in place of a gap's copy: the copy keeps the gap's id",
			live: "P.\n\nSame.\n\nA.\n\nSame.\n\nB.\n\nZ.\n", upload: "A.\n\nSame.\n\nB.\n\nW.\n",
			ids:     map[string]string{"1": "unstorable\x00id"},
			carried: map[string]string{"3": "1"},
		},
		{
			name: "a repeated paragraph whose id the upload names on a callout is read in place of a gap's copy: the copy keeps the gap's id",
			live: "P.\n\nSame.\n\nA.\n\nSame.\n\nB.\n\nZ.\n", upload: "A.\n\nSame.\n\nB.\n\n:::callout{#named-elsewhere}\nNote.\n:::\n",
			ids:     map[string]string{"1": "named-elsewhere"},
			carried: map[string]string{"3": "1"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, err := Parse(row.live)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(live)
			if row.pageIDs != nil {
				nameHeadings(live, row.pageIDs...)
			}
			for block, path := range blockPaths(live) {
				if id, set := row.ids[path]; set {
					block.SetID(id)
				}
			}
			next, err := parseUnstamped(row.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), 0)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(next)
			aligned.givePageIDs()
			stands, err := aligned.In(live, next)
			if err != nil {
				t.Fatal(err)
			}
			liveAt, nextAt := map[string]*Node{}, map[string]*Node{}
			for block, path := range blockPaths(live) {
				liveAt[path] = block
			}
			for block, path := range blockPaths(next) {
				nextAt[path] = block
			}
			for _, path := range row.kept {
				held, uploaded := liveAt[path], nextAt[path]
				if uploaded.ID() != held.ID() {
					t.Errorf("uploaded block %s holds %q, want live block %s's %q", path, uploaded.ID(), path, held.ID())
				}
				if got, want := pageIDOf(uploaded), pageIDOf(held); got != want {
					t.Errorf("uploaded block %s holds the page id %q, want live block %s's %q", path, got, path, want)
				}
				if _, certain := row.stands[path]; !certain && stands[held] != nil {
					t.Errorf("live block %s, which fell back, stands in as an uploaded block", path)
				}
			}
			for _, path := range row.fresh {
				if got := pageIDOf(nextAt[path]); got != "" {
					t.Errorf("uploaded block %s holds the page id %q, want none", path, got)
				}
				for livePath, held := range liveAt {
					if nextAt[path].ID() == held.ID() {
						t.Errorf("uploaded block %s holds live block %s's id %q, want a fresh one", path, livePath, held.ID())
					}
				}
			}
			for livePath, uploadedPath := range row.carried {
				if held, uploaded := liveAt[livePath], nextAt[uploadedPath]; uploaded.ID() != held.ID() {
					t.Errorf("uploaded block %s holds %q, want live block %s's %q", uploadedPath, uploaded.ID(), livePath, held.ID())
				}
			}
			for livePath, uploadedPath := range row.stands {
				if stand := stands[liveAt[livePath]]; stand != nextAt[uploadedPath] {
					t.Errorf("live block %s, whose place is certain, stands in as %s, want uploaded block %s", livePath, blockPaths(next)[stand], uploadedPath)
				}
			}
		})
	}
}
