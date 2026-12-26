package pmdoc

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
)

// roomTreeOf is the tree a room holds of markdown: its parse with no node seeded, as no room
// keeps markdown.
func roomTreeOf(t *testing.T, markdown string) *Node {
	t.Helper()
	tree, err := ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return withoutSeeds(tree)
}

// withoutSeeds is tree with no node seeded.
func withoutSeeds(tree *Node) *Node {
	Walk(tree, func(node *Node) bool {
		node.source = sourceRungs{}
		return true
	})
	return tree
}

func paragraphOf(text string) *Node {
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
}

// A room's tree seeded from the stored version keeps each block it leaves unchanged in the
// version's spelling, a block inserted or deleted before it included; with no seed it is spelled
// from its first choice.
func TestARoomTreeKeepsTheStoredSpellingOfEachBlockItLeavesUnchanged(t *testing.T) {
	t.Parallel()
	for _, row := range writerRungRows {
		stored := "Lead.\n\n" + row.stored + "\nPlain.\n"
		for _, change := range []struct {
			name    string
			change  func(tree *Node)
			written func(block string) string
			seeded  int
		}{
			{"another block edited", func(tree *Node) { tree.Children[2].Children[0].Text = "Edited." },
				func(block string) string { return "Lead.\n\n" + block + "\nEdited.\n" }, 2},
			{"a block inserted before it", func(tree *Node) { tree.Children = slices.Insert(tree.Children, 0, paragraphOf("New.")) },
				func(block string) string { return "New.\n\nLead.\n\n" + block + "\nPlain.\n" }, 3},
			{"a block deleted before it", func(tree *Node) { tree.Children = tree.Children[1:] },
				func(block string) string { return block + "\nPlain.\n" }, 2},
		} {
			t.Run(row.name+"/"+change.name, func(t *testing.T) {
				t.Parallel()
				seeds, err := StoredSeeds(stored)
				if err != nil {
					t.Fatal(err)
				}
				unseeded, tree := roomTreeOf(t, stored), roomTreeOf(t, stored)
				for _, each := range []*Node{unseeded, tree} {
					change.change(each)
					EnsureBlockIDs(each)
				}
				if spelling := spelledLossless(t, unseeded); spelling.Markdown != change.written(row.first) {
					t.Fatalf("Spell() of the unseeded room writes %q, want %q", spelling.Markdown, change.written(row.first))
				}
				if seeded := seeds.Seed(tree); seeded != change.seeded {
					t.Fatalf("Seed() seeded %d blocks, want %d", seeded, change.seeded)
				}
				if spelling := spelledLossless(t, tree); spelling.Markdown != change.written(row.stored) {
					t.Fatalf("Spell() of the seeded room writes %q, want %q", spelling.Markdown, change.written(row.stored))
				}
			})
		}
	}
}

// Two equal blocks a version stores in two faithful spellings may each take the other's seeds,
// since equal blocks align by their place: each seed is a start the block's reading verifies, so
// both still read back and nothing is lost, also where the first copy is deleted and the second
// takes the first's spelling.
func TestEqualBlocksStoredInTwoSpellingsEachReadBackSeeded(t *testing.T) {
	t.Parallel()
	const references, raw = "[x](https://u.test \"a&#10;b\")\n", "[x](https://u.test \"a\nb\")\n"
	stored := references + "\n" + raw + "\nPlain.\n"
	for _, row := range []struct {
		name    string
		change  func(tree *Node)
		written string
	}{
		{"another block edited", func(tree *Node) { tree.Children[2].Children[0].Text = "Edited." }, references + "\n" + raw + "\nEdited.\n"},
		{"the first copy deleted", func(tree *Node) { tree.Children = tree.Children[1:] }, references + "\nPlain.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seeds, err := StoredSeeds(stored)
			if err != nil {
				t.Fatal(err)
			}
			tree := roomTreeOf(t, stored)
			row.change(tree)
			seeds.Seed(tree)
			spelling := spelledLossless(t, tree)
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if spelling.Markdown != row.written {
				t.Fatalf("Spell() of the seeded room writes %q, want %q", spelling.Markdown, row.written)
			}
		})
	}
}

// A block between two inserts keeps its stored spelling: blocks that differ only in an attribute,
// here a link's destination, anchor apart, and one of equal blocks, which nothing anchors, takes
// the seeds of an equal stored block.
func TestABlockBetweenTwoInsertsKeepsItsStoredSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		links [3]string
	}{
		{"three links to three places", [3]string{"https://a.test", "https://b.test", "https://c.test"}},
		{"three equal links", [3]string{"https://a.test", "https://a.test", "https://a.test"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			block := func(link string) string { return "[x](" + link + " \"a&#10;b\")\n" }
			stored := block(row.links[0]) + "\n" + block(row.links[1]) + "\n" + block(row.links[2])
			seeds, err := StoredSeeds(stored)
			if err != nil {
				t.Fatal(err)
			}
			tree := roomTreeOf(t, stored)
			tree.Children = []*Node{tree.Children[0], paragraphOf("One."), tree.Children[1], paragraphOf("Two."), tree.Children[2]}
			EnsureBlockIDs(tree)
			if seeded := seeds.Seed(tree); seeded != 3 {
				t.Fatalf("Seed() seeded %d blocks, want the three stored", seeded)
			}
			want := block(row.links[0]) + "\nOne.\n\n" + block(row.links[1]) + "\nTwo.\n\n" + block(row.links[2])
			if spelling := spelledLossless(t, tree); spelling.Markdown != want {
				t.Fatalf("Spell() of the seeded room writes %q, want %q", spelling.Markdown, want)
			}
		})
	}
}

// A room's read of a spelling stored near its room holds no seed, and spelled again from its
// first choice it loses where the stored spelling lost nothing: a generated paragraph whose
// spelling one byte under its first choice reads back as a tree that first choice does not reach
// within that room. Seeded from the stored version, it is spelled again as stored. The row's
// spelling in that room passes its work bound, which stops it short of the loss this test guards,
// so each spelling here runs with no bound.
func TestARoomReadOfASpellingStoredNearItsRoomIsSpelledAgainAsStored(t *testing.T) {
	t.Parallel()
	var tree *Node
	for _, row := range manyCandidateTrees() {
		if row.name == "paragraph/7" {
			tree = row.tree
		}
	}
	EnsureBlockIDs(tree)
	room := firstChoiceSize(t, tree) - 1
	stored := spelledWithNoBound(t, tree, room)
	if !stored.Fits {
		t.Fatalf("Spell() within %d bytes does not fit", room)
	}
	if again := spelledWithNoBound(t, roomTreeOf(t, stored.Markdown), room); len(again.Losses) == 0 {
		t.Fatalf("the unseeded read of %q loses nothing within %d bytes, want the loss this row guards", stored.Markdown, room)
	}
	seeds, err := StoredSeeds(stored.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	read := roomTreeOf(t, stored.Markdown)
	seeds.Seed(read)
	again := spelledWithNoBound(t, read, room)
	if len(again.Losses) != 0 || again.Markdown != stored.Markdown {
		t.Fatalf("Spell() of the seeded read within %d bytes writes %q and loses %v, want %q and nothing", room, again.Markdown, again.Losses, stored.Markdown)
	}
}

// spelledWithNoBound is Spell of tree within room with no work bound.
func spelledWithNoBound(t *testing.T, tree *Node, room int) DocumentSpelling {
	t.Helper()
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	spelling, _, _, err := spellWithBudget(valid.Node(), room, &spellBudget{bound: math.MaxUint64})
	if err != nil {
		t.Fatal(err)
	}
	if spelling.Stopped {
		t.Fatalf("Spell() within %d bytes with no bound stopped at Work=%d", room, spelling.Work)
	}
	return spelling
}

// A typed block takes the stored block's seeds only under the stored block's id: stored markdown
// writes a typed block's id, so a block under another id is another block.
func TestATypedBlockTakesSeedsUnderItsOwnIDAlone(t *testing.T) {
	t.Parallel()
	const stored = ":::callout{#note}\n[x](https://u.test \"a&#10;b\")\n:::\n"
	for _, row := range []struct {
		id     string
		seeded int
		title  string
	}{
		{"note", 1, "\"a&#10;b\""},
		{"other", 0, "\"a\nb\""},
	} {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			seeds, err := StoredSeeds(stored)
			if err != nil {
				t.Fatal(err)
			}
			tree := roomTreeOf(t, stored)
			tree.Children[0].Attrs.BlockID = Some(row.id)
			if seeded := seeds.Seed(tree); seeded != row.seeded {
				t.Fatalf("Seed() seeded %d blocks under id %q, want %d", seeded, row.id, row.seeded)
			}
			if spelling := spelledLossless(t, tree); !strings.Contains(spelling.Markdown, row.title) {
				t.Fatalf("Spell() of the block under id %q writes %q, want its title %s", row.id, spelling.Markdown, row.title)
			}
		})
	}
}

// Seed's counted work per block stays the same at four times the blocks, half of them repeats of
// one paragraph, which anchor nothing, and it seeds every block a room's edit of one leaves
// unchanged.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestSeedingIsLinearInTheBlocks(t *testing.T) {
	const child = "PMDOC_SEED_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 1)
		return
	}
	perBlock := func(n int) float64 {
		var stored strings.Builder
		for i := range n {
			if i%2 == 0 {
				fmt.Fprintf(&stored, "[x](https://u.test \"a&#10;%d\")\n\n", i)
			} else {
				stored.WriteString("Repeated.\n\n")
			}
		}
		seeds, err := StoredSeeds(stored.String())
		if err != nil {
			t.Fatal(err)
		}
		tree := roomTreeOf(t, stored.String())
		tree.Children[n/2].Children[0].Text = "Edited."
		before := spellWorkSnapshot()
		seeded := seeds.Seed(tree)
		work := spellWorkSnapshot().minus(before)
		if seeded != n-1 {
			t.Fatalf("Seed() of %d blocks, one edited, seeded %d, want %d", n, seeded, n-1)
		}
		return float64(work.total()) / float64(n)
	}
	small, large := perBlock(1000), perBlock(4000)
	requireWorkGrowsLinearly(t, "Seed", small, large)
	alonetest.Measured(t, "Seed: %.1f bytes of work per block at 1,000 blocks, %.1f at 4,000", small, large)
}
