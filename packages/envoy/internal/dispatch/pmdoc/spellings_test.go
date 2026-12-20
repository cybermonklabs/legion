package pmdoc

import (
	"reflect"
	"testing"
)

// A write's Spellings gives a tree it spelled already the same spelling again, and spells again a
// tree that differs from the first in its text, its seeds (the rungs its markdown wrote it at) or
// the form's room. Each row whose second spelling must be spelled again checks that the two
// spellings differ, so a key that left out what the row changes would give it the first.
func TestAWriteSpellsATreeOnceInOneFormAndRoom(t *testing.T) {
	t.Parallel()
	var paragraph *Node
	for _, row := range manyCandidateTrees() {
		if row.name == "paragraph/7" {
			paragraph = row.tree
		}
	}
	EnsureBlockIDs(paragraph)
	unbound, err := Form{}.Spell(paragraph)
	if err != nil {
		t.Fatal(err)
	}
	changed := copySeeded(paragraph)
	changed.Children[0].Children = append(changed.Children[0].Children, &Node{Type: "text", Text: " changed"})
	seeded, err := ParseForWrite("[x](https://u.test \"a&#10;b\")\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name                 string
		first, again         *Node
		firstForm, againForm Form
		spelled              int
	}{
		{"the same tree again, copied", paragraph, copySeeded(paragraph), Form{}, Form{}, 1},
		{"the same tree in the same room", paragraph, paragraph, Form{}.Within(unbound.UnboundBytes - 1), Form{}.Within(unbound.UnboundBytes - 1), 1},
		{"a changed tree", paragraph, changed, Form{}, Form{}, 2},
		{"the same tree in another room", paragraph, copySeeded(paragraph), Form{}, Form{}.Within(unbound.UnboundBytes - 1), 2},
		{"the same tree with no seeds", seeded, cloneNode(seeded), Form{}, Form{}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var spellings Spellings
			first, err := spellings.Spell(row.firstForm, row.first)
			if err != nil {
				t.Fatal(err)
			}
			got, err := spellings.Spell(row.againForm, row.again)
			if err != nil {
				t.Fatal(err)
			}
			want, err := row.againForm.Spell(row.again)
			if err != nil {
				t.Fatal(err)
			}
			requireSameSpelling(t, got, want)
			if spellings.Spelled() != row.spelled {
				t.Errorf("Spellings spelled %d trees, want %d", spellings.Spelled(), row.spelled)
			}
			if row.spelled > 1 && sameSpelling(first, want) {
				t.Fatalf("the row's two spellings are one spelling, %q: it tells nothing apart", want.Markdown)
			}
			if got.Tree != row.again && want.Tree == row.again {
				t.Error("a spelling given again names the first tree, want the tree given")
			}
		})
	}
}

// requireSpellingAsRendered fails unless Spell of tree within room, and within one byte, which no
// rendering fits, are what a write that spells a tree once takes them for
// (DocumentSpelling.TookFallback): UnboundBytes is the length of tree's render; a spelling that
// took no fallback writes that render, its offsets included, and is the spelling with no room; and
// one that took one fits.
func requireSpellingAsRendered(t *testing.T, tree *Node, room int) {
	t.Helper()
	markdown, offsets, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	unbound, err := Form{}.Spell(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range []int{room, 1} {
		spelling, err := Form{}.Within(room).Spell(tree)
		if err != nil {
			t.Fatal(err)
		}
		if !spelling.Rendered {
			return
		}
		if spelling.UnboundBytes != len(markdown) {
			t.Errorf("Spell() within %d bytes names %d unbound bytes, want the render's %d", room, spelling.UnboundBytes, len(markdown))
		}
		if spelling.TookFallback() {
			if !spelling.Fits || spelling.UnboundBytes <= room {
				t.Errorf("Spell() within %d bytes took a fallback, fits %v, with %d unbound bytes, want it to fit what did not", room, spelling.Fits, spelling.UnboundBytes)
			}
			continue
		}
		if spelling.Markdown != markdown || !reflect.DeepEqual(spelling.Offsets, offsets) {
			t.Errorf("Spell() within %d bytes took no fallback and writes %q, want the render's %q", room, spelling.Markdown, markdown)
		}
		spelling.Fits = unbound.Fits
		requireSameSpelling(t, spelling, unbound)
	}
}

// requireSameSpelling fails unless got is want: its tree, losses, rendering, offsets, fit, unbound
// bytes and read-back.
func requireSameSpelling(t *testing.T, got, want DocumentSpelling) {
	t.Helper()
	if differ := spellingDifferences(got, want); len(differ) > 0 {
		t.Fatalf("the spelling differs in %v: it writes %q, fits %v, losing %v, want %q, fits %v, losing %v", differ, got.Markdown, got.Fits, got.Losses, want.Markdown, want.Fits, want.Losses)
	}
}

func sameSpelling(got, want DocumentSpelling) bool { return len(spellingDifferences(got, want)) == 0 }

// spellingDifferences names each part of a spelling in which got is not want.
func spellingDifferences(got, want DocumentSpelling) []string {
	var differ []string
	for _, part := range []struct {
		name string
		same bool
	}{
		{"tree", got.Tree.EqualWithBlockIDs(want.Tree)},
		{"losses", reflect.DeepEqual(got.Losses, want.Losses)},
		{"rendered", got.Rendered == want.Rendered},
		{"markdown", got.Markdown == want.Markdown},
		{"offsets", reflect.DeepEqual(got.Offsets, want.Offsets)},
		{"fits", got.Fits == want.Fits},
		{"unbound bytes", got.UnboundBytes == want.UnboundBytes},
		{"read-back", got.ReadBack.Markdown == want.ReadBack.Markdown && got.ReadBack.Tree.Equal(want.ReadBack.Tree)},
	} {
		if !part.same {
			differ = append(differ, part.name)
		}
	}
	return differ
}
