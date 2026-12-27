package pmdoc

import "testing"

func TestAFallenBackPartCarriesIDsAsTheUpdatePairsItsChildren(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, upload string
		kept, fresh        []string
		ids, carried       map[string]string
	}{
		{
			name: "repeated paragraphs at both ends of the document, with the unique ones between them swapped",
			live: "TBD.\n\nTBD.\n\nA.\n\nB.\n\nTBD.\n\nTBD.\n", upload: "TBD.\n\nTBD.\n\nB.\n\nA.\n\nTBD.\n\nTBD.\n",
			kept: []string{"0", "1", "4", "5"},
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
				if stand := stands[held]; stand != nil {
					t.Errorf("live block %s, which fell back, stands in as an uploaded block", path)
				}
			}
			for _, path := range row.fresh {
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
		})
	}
}
