package pmdoc

import (
	"reflect"
	"strings"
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
	changed := cloneNode(paragraph)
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
		{"the same tree again, copied", paragraph, cloneNode(paragraph), Form{}, Form{}, 1},
		{"the same tree in the same room", paragraph, paragraph, Form{}.Within(len(unbound.Markdown) - 1), Form{}.Within(len(unbound.Markdown) - 1), 1},
		{"a changed tree", paragraph, changed, Form{}, Form{}, 2},
		{"the same tree in another room", paragraph, cloneNode(paragraph), Form{}, Form{}.Within(len(unbound.Markdown) - 1), 2},
		{"the same tree with no seeds", seeded, withoutSeeds(cloneNode(seeded)), Form{}, Form{}, 2},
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

// requireSpellingAsRendered fails unless Spell of tree within room, within one byte less than its
// render and within one byte, which no rendering fits, are what a write that spells a tree once
// takes them for (DocumentSpelling.Fitted): a spelling is Fitted exactly where the render passes
// the room and the spelling fits it, and then keeps that render, its offsets included, as
// Unbound; and one that is not writes that render and is the spelling with no room.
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
	for _, room := range []int{room, len(markdown) - 1, 1} {
		spelling, err := Form{}.Within(room).Spell(tree)
		if err != nil {
			t.Fatal(err)
		}
		if !spelling.Rendered {
			return
		}
		if fitted := spelling.Fits && len(markdown) > room; spelling.Fitted != fitted {
			t.Errorf("Spell() within %d bytes of a %d-byte render, fits %v, is fitted %v, want %v", room, len(markdown), spelling.Fits, spelling.Fitted, fitted)
		}
		if spelling.Fitted {
			if spelling.Unbound != markdown || !reflect.DeepEqual(spelling.UnboundOffsets, offsets) {
				t.Errorf("Spell() within %d bytes is fitted and keeps %q unbound, want the render's %q", room, spelling.Unbound, markdown)
			}
			continue
		}
		if spelling.Markdown != markdown || !reflect.DeepEqual(spelling.Offsets, offsets) {
			t.Errorf("Spell() within %d bytes is not fitted and writes %q, want the render's %q", room, spelling.Markdown, markdown)
		}
		spelling.Fits = unbound.Fits
		requireSameSpelling(t, spelling, unbound)
	}
}

// A spelling the fit brings within its room by writing titles raw again, which loses nothing, is
// Fitted: the render passes the room, and the spelling writes other bytes. Each title here is
// seeded at its references by the parse, and written raw it is four bytes shorter.
func TestASpellingItsTitlesBringWithinItsRoomIsFitted(t *testing.T) {
	t.Parallel()
	tree, err := ParseForWrite(strings.Repeat("see [x](https://u.test \"a&#10;b\")\n\n", 1_000), nil)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	room := len(markdown) - 2
	spelling, err := Form{}.Within(room).Spell(tree)
	if err != nil {
		t.Fatal(err)
	}
	if !spelling.Fits || len(spelling.Losses) != 0 || len(spelling.Markdown) > room {
		t.Fatalf("Spell() within %d bytes fits %v in %d bytes, losing %v, want the titles raw again within it, losing nothing", room, spelling.Fits, len(spelling.Markdown), spelling.Losses)
	}
	if !spelling.Fitted || spelling.Unbound != markdown {
		t.Fatalf("Spell() within %d bytes is fitted %v, keeping %d unbound bytes, want it fitted, keeping the render's %d", room, spelling.Fitted, len(spelling.Unbound), len(markdown))
	}
}

// requireSameSpelling fails unless got is want: its tree, losses, rendering, offsets, fit, its
// rendering with no room and read-back.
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
		{"unbound", got.Fitted == want.Fitted && got.Unbound == want.Unbound && reflect.DeepEqual(got.UnboundOffsets, want.UnboundOffsets)},
		{"read-back", got.ReadBack.Markdown == want.ReadBack.Markdown && got.ReadBack.Tree.Equal(want.ReadBack.Tree)},
	} {
		if !part.same {
			differ = append(differ, part.name)
		}
	}
	return differ
}
