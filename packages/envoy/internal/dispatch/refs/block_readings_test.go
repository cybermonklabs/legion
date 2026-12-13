package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// indexVersion stores markdown as version number of document artifact, written by renderer
// version stamp at at, indexes blocks for it, and answers how the plan answered the readings it
// compared.
func indexVersion(t *testing.T, tx pgx.Tx, artifact string, number, stamp int, at time.Time, markdown string, blocks []model.ArtifactBlock) ReadingCounts {
	t.Helper()
	ctx := context.Background()
	insertRenderedVersion(t, tx, artifact, number, markdown, stamp, at)
	counts := planVersion(t, tx, artifact, number, at, markdown, blocks).ReadingCounts()
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, number, at, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version %d: won %t, %v", number, won, err)
	}
	return counts
}

// planVersion plans the block index of version number of document artifact, stored already, as
// IndexBlocks would, without writing it.
func planVersion(t *testing.T, tx pgx.Tx, artifact string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock) BlockIndexing {
	t.Helper()
	ctx := context.Background()
	index, err := ReadBlockIndex(ctx, tx, artifact)
	if err != nil {
		t.Fatal(err)
	}
	record, err := ReadIndexedVersion(ctx, tx, artifact, number)
	if err != nil {
		t.Fatal(err)
	}
	indexing, err := PlanBlocks(ctx, tx, index, BlockIndexMarkingRule, at, VersionBlocks{
		ArtifactID: artifact, Record: record, Number: number, At: at, Markdown: markdown, Blocks: blocks,
	})
	if err != nil {
		t.Fatal(err)
	}
	return indexing
}

// A block whose earlier reading the plan cannot place keeps the byte rule, and the plan counts it
// as unknown rather than as a comparison made: a pass over a version no pass indexed, and a block
// whose row's parents leave it on two blocks of its sum, which read apart. A respelled block that
// reads the same counts as the same, and a reworded one as different.
func TestTheReadingsAPlanCannotMakeAreCounted(t *testing.T) {
	t.Parallel()
	type cut = struct{ nodeType, text string }
	for _, row := range []struct {
		name   string
		before string
		cuts   []cut
		after  func(tree *pmdoc.Node)
		skip   bool
		want   ReadingCounts
	}{
		{
			name:   "a respelled list reads the same",
			before: "* a\n* b\n\nClosing paragraph.\n",
			cuts:   []cut{{"bullet_list", "* a\n* b"}, {"paragraph", "a"}, {"paragraph", "b"}, {"paragraph", "Closing paragraph."}},
			after: func(tree *pmdoc.Node) {
				tree.Children[1].Children[0].Text = "Closing paragraph, reworded."
			},
			want: ReadingCounts{Same: 1, Different: 1},
		},
		{
			name:   "a block its parents leave on two blocks of its sum",
			before: "- a\n\n  * b\n    * c\n-   d\n\n    * b\n    * c\n",
			cuts: []cut{
				{"bullet_list", "- a\n\n  * b\n    * c\n-   d\n\n    * b\n    * c"}, {"paragraph", "a"},
				{"bullet_list", "* b\n    * c"}, {"paragraph", "b"}, {"bullet_list", "* c"}, {"paragraph", "c"},
				{"paragraph", "d"}, {"bullet_list", "* b\n    * c"}, {"paragraph", "b"}, {"paragraph", "c"},
			},
			after: func(tree *pmdoc.Node) {
				tree.Children = []*pmdoc.Node{tree.Children[0].Children[0].Children[1]}
			},
			want: ReadingCounts{Unknown: 2, Ambiguous: 2},
		},
		{
			name:   "a pass over a version no pass indexed",
			before: "* a\n* b\n",
			cuts:   []cut{{"bullet_list", "* a\n* b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			after:  func(*pmdoc.Node) {},
			skip:   true,
			want:   ReadingCounts{Unknown: 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "readings-md")
			tree, _ := indexOtherRendererVersionOne(t, tx, artifact, row.before, row.cuts)
			row.after(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			number, at := 2, versionOneAt.Add(time.Hour)
			if row.skip {
				insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, at)
				number, at = 3, at.Add(time.Hour)
			}
			insertRenderedVersion(t, tx, artifact, number, markdown, pmdoc.RendererVersion, at)
			if counts := planVersion(t, tx, artifact, number, at, markdown, blocks).ReadingCounts(); counts != row.want {
				t.Errorf("version %d of %q, written %q, counts the readings %+v, want %+v", number, row.before, markdown, counts, row.want)
			}
		})
	}
}

// Equal bytes can read otherwise in another container. A block whose container moved or changed
// is compared by its reading in place, and a slice its row's parents place is told apart from an
// equal slice elsewhere. A move that reads the same keeps the block's version; a row that names no
// node keeps the byte rule.
func TestEqualBlockBytesAreComparedInTheirDocumentContext(t *testing.T) {
	t.Parallel()
	type cut = struct{ nodeType, text string }
	liftAndNest := func(tree *pmdoc.Node) *pmdoc.Node {
		list := tree.Children[0].Children[0].Children[1]
		itemB, itemC := list.Children[0], list.Children[1]
		itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
		list.Children = []*pmdoc.Node{itemB}
		tree.Children = []*pmdoc.Node{list}
		return list
	}
	nestedCuts := []cut{{"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}}
	for _, row := range []struct {
		name             string
		before           string
		cuts             []cut
		block            int
		move             func(*pmdoc.Node) *pmdoc.Node
		changed, unnamed bool
		after            string
		afterCuts        []cut
	}{
		{
			name:   "a list lifted out of its item nests what it held beside",
			before: "- a\n  - b\n  - c\n", cuts: nestedCuts, block: 2, move: liftAndNest, changed: true,
		},
		{
			name:   "a moved paragraph reads the same",
			before: "- a\n\n  b\n  c\n",
			cuts:   []cut{{"bullet_list", "- a\n\n  b\n  c"}, {"paragraph", "a"}, {"paragraph", "b\n  c"}},
			block:  2,
			after:  "b\n  c\n", afterCuts: []cut{{"paragraph", "b\n  c"}},
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				paragraph := tree.Children[0].Children[0].Children[1]
				tree.Children = []*pmdoc.Node{paragraph}
				return paragraph
			},
		},
		{
			name:   "equal slices in two containers are told apart by their parents",
			before: "- a\n  - b\n  - c\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- b\n  - c\n:::\n",
			cuts: append(slices.Clone(nestedCuts), cut{"callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\n- b\n  - c\n:::"},
				cut{"bullet_list", "- b\n  - c"}, cut{"paragraph", "b"}, cut{"bullet_list", "- c"}, cut{"paragraph", "c"}),
			block: 6,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				list := tree.Children[1].Children[0]
				tree.Children = []*pmdoc.Node{list}
				return list
			},
		},
		{
			name:   "a row without a node keeps the byte rule",
			before: "- a\n  - b\n  - c\n", cuts: nestedCuts, block: 2, move: liftAndNest, unnamed: true,
		},
		{
			name:   "a block whose parent keeps its id while its own bytes change",
			before: "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::\n",
			cuts: []cut{{"bullet_list", "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::"}, {"paragraph", "a"},
				{"callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}},
			block: 3, changed: true,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				callout := tree.Children[0].Children[0].Children[1]
				list := callout.Children[0]
				itemB, itemC := list.Children[0], list.Children[1]
				itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
				list.Children = []*pmdoc.Node{itemB}
				tree.Children = []*pmdoc.Node{callout}
				return list
			},
		},
		{
			name:   "a top-level list whose first line another renderer indented",
			before: "  - a\n  - b\n",
			cuts:   []cut{{"bullet_list", "- a\n  - b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			block:  0, changed: true,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				list := tree.Children[0]
				itemA, itemB := list.Children[0], list.Children[1]
				itemA.Children = append(itemA.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemB}})
				list.Children = []*pmdoc.Node{itemA}
				return list
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "moved-md")
			tree, recorded := indexOtherRendererVersionOne(t, tx, artifact, row.before, row.cuts)
			block := recorded[row.block]
			if row.unnamed {
				if _, err := tx.Exec(ctx, `update document_blocks set node_kind = null, node_address = null, parent_block_id = null
					where artifact_id = $1 and block_id = $2`, artifact, block.ID); err != nil {
					t.Fatal(err)
				}
			}
			moved := row.move(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			if row.after != "" {
				markdown, blocks = row.after, respelledVersionBlocks(t, tree, row.after, row.afterCuts)
			}
			var body string
			for _, now := range blocks {
				if now.ID == block.ID {
					body = markdown[now.From:now.To]
				}
			}
			if moved.ID() != block.ID || body != row.before[block.From:block.To] {
				t.Fatalf("the moved block is %s written %q, want %s with its recorded bytes %q",
					moved.ID(), body, block.ID, row.before[block.From:block.To])
			}
			versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)
			wantVersion, wantAt := 1, versionOneAt
			if row.changed {
				wantVersion, wantAt = 2, versionTwoAt
			}
			version, at, sum, texts := indexedChange(t, tx, artifact, block.ID, 2)
			if version != wantVersion || !at.Equal(wantAt) || sum != BlockTextSum(body) || (len(texts) == 1) != row.changed {
				t.Errorf("the moved block stands at version %d (%s), sum %s, recorded texts %q; want version %d (%s), the same bytes, changed %t",
					version, at, sum, texts, wantVersion, wantAt, row.changed)
			}
			insertRenderedVersion(t, tx, artifact, 3, markdown, pmdoc.RendererVersion, versionTwoAt.Add(time.Hour))
			if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, versionTwoAt.Add(time.Hour), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index the unchanged version 3: won %t, %v", won, err)
			}
			if version, _, _, texts := indexedChange(t, tx, artifact, block.ID, 3); version != wantVersion || len(texts) != 0 {
				t.Errorf("the unchanged version 3 leaves the block at version %d with texts %q, want version %d and no text at version 3", version, texts, wantVersion)
			}
		})
	}
}

// mixedDocument holds a block of each kind this build's writer and the editor's engine spell
// differently - a link's bracketed words, a table's padding, bullet markers, a rule, a list in a
// quote and a nested list - and a typed block holding a list, which both spell alike.
const mixedDocument = "See [**RFC** [7231]](https://x.test) for details.\n\n| header |\n| --- |\n| cell |\n\n- a\n- b\n\nfirst\n\n---\n\n" +
	"> - quoted\n> - list\n\n- outer\n  - inner one\n  - inner two\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- in\n- callout\n:::\n\nClosing paragraph.\n"

// engineRewordedDocument is mixedDocument with its closing paragraph reworded, as the editor's
// engine writes it (pmdoc's testdata/engine-spelled-versions.json, "mixed v2").
const engineRewordedDocument = "See [**RFC** \\[7231\\]](https://x.test) for details.\n\n| header |\n| ------ |\n| cell   |\n\n* a\n* b\n\nfirst\n\n***\n\n" +
	"> * quoted\n> * list\n\n* outer\n  * inner one\n  * inner two\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- in\n- callout\n:::\n\nClosing paragraph, reworded.\n"

// While a release rolls, a build that writes with the editor's engine writes the next version in
// its own spelling, rewording one paragraph, and then this build writes the one after, rewording
// another. Each block neither version reworded reads the same in place at every version, so it
// keeps version 1 though its bytes changed twice; each reworded paragraph takes the version that
// reworded it. No block's reading is left unknown.
func TestABlockAnotherBuildRespelledKeepsItsVersionAcrossTheNextWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, before, respelled string }{
		{"mixed", mixedDocument, engineRewordedDocument},
		{"identical rules", "first\n\n---\n\nmiddle\n\n---\n\nClosing paragraph.\n",
			"first\n\n***\n\nmiddle\n\n***\n\nClosing paragraph, reworded.\n"},
		{"identical lists", "first\n\n- x\n- y\n\nmiddle\n\n- x\n- y\n\nClosing paragraph.\n",
			"first\n\n* x\n* y\n\nmiddle\n\n* x\n* y\n\nClosing paragraph, reworded.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "rolling-md")
			tree, err := pmdoc.ParseRendering(row.before)
			if err != nil {
				t.Fatal(err)
			}
			markdown, blocks := renderedBlocks(t, tree)
			if markdown != row.before {
				t.Fatalf("this build writes %q, the test needs %q", markdown, row.before)
			}
			insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
			if _, won, _, err := IndexBlocks(context.Background(), tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index version 1: won %t, %v", won, err)
			}
			reword := func(was, now string) string {
				id := ""
				pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
					if node.Type == "paragraph" && len(node.Children) == 1 && node.Children[0].Text == was {
						node.Children[0].Text, id = now, node.ID()
					}
					return true
				})
				if id == "" {
					t.Fatalf("no paragraph reads %q", was)
				}
				return id
			}

			closing := reword("Closing paragraph.", "Closing paragraph, reworded.")
			rendering, renderingBlocks := renderedBlocks(t, tree)
			respelled, placed := pmdoc.PlacedIn(row.respelled, rendering, renderingBlocks)
			if !placed {
				t.Fatalf("the engine's %q is not placed as this build's %q", row.respelled, rendering)
			}
			versionTwoAt := versionOneAt.Add(time.Hour)
			if counts := indexVersion(t, tx, artifact, 2, pmdoc.RendererVersion+1, versionTwoAt, row.respelled, respelled); counts.Unknown != 0 || counts.Same == 0 {
				t.Errorf("version 2, the engine's spelling, counts the readings %+v; want no unknown and some the same", counts)
			}

			first := reword("first", "first, again")
			thisBuild, thisBuildBlocks := renderedBlocks(t, tree)
			versionThreeAt := versionTwoAt.Add(time.Hour)
			if counts := indexVersion(t, tx, artifact, 3, pmdoc.RendererVersion, versionThreeAt, thisBuild, thisBuildBlocks); counts.Unknown != 0 || counts.Same == 0 {
				t.Errorf("version 3, this build's spelling, counts the readings %+v; want no unknown and some the same", counts)
			}
			for _, block := range thisBuildBlocks {
				body := thisBuild[block.From:block.To]
				wantVersion, wantAt, wantTexts := 1, versionOneAt, []string{}
				switch block.ID {
				case closing:
					wantVersion, wantAt = 2, versionTwoAt
				case first:
					wantVersion, wantAt, wantTexts = 3, versionThreeAt, []string{body}
				}
				version, changedAt, sum, texts := indexedChange(t, tx, artifact, block.ID, 3)
				if version != wantVersion || !changedAt.Equal(wantAt) || sum != BlockTextSum(body) || !slices.Equal(texts, wantTexts) {
					t.Errorf("%s written %q stands at version %d (%s), sum %s, texts at version 3 %q; want version %d (%s), its sum, texts %q",
						block.Type, body, version, changedAt, sum, texts, wantVersion, wantAt, wantTexts)
				}
			}
		})
	}
}

// A pass over a version that no pass indexed reads no block's earlier reading: version 2 changed
// item b and version 3 restores it in the engine's spelling, so the list keeps no version a
// reading of versions 1 and 3 alone would give it, and takes version 3, where its text stands.
func TestAPassOverAnUnindexedVersionKeepsNoVersionByReading(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "skipped-md")
	tree, err := pmdoc.ParseRendering("- a\n- b\n\nClosing paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, blocks := renderedBlocks(t, tree)
	insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 1: won %t, %v", won, err)
	}
	itemB := tree.Children[0].Children[1].Children[0].Children[0]
	itemB.Text = "c"
	changed, _ := renderedBlocks(t, tree)
	insertRenderedVersion(t, tx, artifact, 2, changed, pmdoc.RendererVersion, versionOneAt.Add(time.Hour))
	itemB.Text = "b"
	const restored = "* a\n* b\n\nClosing paragraph.\n"
	restoredBlocks, placed := pmdoc.PlacedIn(restored, markdown, blocks)
	if !placed {
		t.Fatalf("%q is not placed as %q", restored, markdown)
	}
	at := versionOneAt.Add(2 * time.Hour)
	if counts := indexVersion(t, tx, artifact, 3, pmdoc.RendererVersion+1, at, restored, restoredBlocks); counts != (ReadingCounts{Unknown: 1}) {
		t.Errorf("version 3 counts the readings %+v, want the list unknown", counts)
	}
	list := restoredBlocks[0]
	body := restored[list.From:list.To]
	if version, changedAt, sum, texts := indexedChange(t, tx, artifact, list.ID, 3); version != 3 || !changedAt.Equal(at) ||
		sum != BlockTextSum(body) || !slices.Equal(texts, []string{body}) {
		t.Errorf("the list written %q stands at version %d (%s), sum %s, texts %q; want version 3 (%s), its sum and its text",
			body, version, changedAt, sum, texts, at)
	}
}

// A version that changes a block's text, a mark, an attribute, the id of a typed block it holds,
// or its nesting changes the block's reading in place, and the block takes that version, though
// another renderer wrote it.
func TestAGenuineChangeTakesTheNewVersion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		change         func(tree *pmdoc.Node)
	}{
		{"text", "- Alpha beta.\n", func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Children[0].Children[0].Text = "Alpha gamma."
		}},
		{"mark", "Alpha beta.\n", func(tree *pmdoc.Node) {
			tree.Children[0].Children = []*pmdoc.Node{
				{Type: "text", Text: "Alpha "}, {Type: "text", Text: "beta", Marks: []pmdoc.Mark{{Type: "strong"}}}, {Type: "text", Text: "."},
			}
		}},
		{"attribute", "# Title\n", func(tree *pmdoc.Node) {
			tree.Children[0].Attrs.Core = pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}
		}},
		{"id of a typed block it holds", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n> Body.\n> :::\n", func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Attrs.BlockID = pmdoc.Some("c2")
		}},
		{"nesting", "- a\n- b\n", func(tree *pmdoc.Node) {
			list := tree.Children[0]
			itemA, itemB := list.Children[0], list.Children[1]
			itemA.Children = append(itemA.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemB}})
			list.Children = []*pmdoc.Node{itemA}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "genuine-md")
			tree, err := pmdoc.ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			markdown, blocks := renderedBlocks(t, tree)
			insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
			if _, won, _, err := IndexBlocks(ctx, tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index version 1: won %t, %v", won, err)
			}
			block := blocks[0]
			row.change(tree)
			pmdoc.EnsureBlockIDs(tree)
			later, laterBlocks := renderedBlocks(t, tree)
			var body string
			for _, now := range laterBlocks {
				if now.ID == block.ID {
					body = later[now.From:now.To]
				}
			}
			if body == "" {
				t.Fatalf("version 2 %q holds no block %s", later, block.ID)
			}
			at := versionOneAt.Add(time.Hour)
			if counts := indexVersion(t, tx, artifact, 2, pmdoc.RendererVersion+1, at, later, laterBlocks); counts.Different == 0 || counts.Unknown != 0 {
				t.Errorf("version 2 %q counts the readings %+v, want the changed block different", later, counts)
			}
			if version, changedAt, _, texts := indexedChange(t, tx, artifact, block.ID, 2); version != 2 || !changedAt.Equal(at) ||
				!slices.Equal(texts, []string{body}) {
				t.Errorf("%s written %q at version 1 and %q at version 2 stands at version %d (%s), texts %q; want version 2 with its text",
					block.Type, markdown[block.From:block.To], body, version, changedAt, texts)
			}
		})
	}
}

// The graph backfill can name a nested block's node without writing its parent column, so its row
// says it stood at the top level. Where a top-level block held the same bytes, the row's place is
// that block's too, and the plan answers Unknown and Ambiguous rather than reading the top-level
// block as the nested one's earlier reading: here the nested list held b beside c, and the
// top-level list with its bytes held c under b, as the lifted list now does.
func TestARowWithoutItsParentCannotTakeATopLevelBlocksReading(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "unparented-md")
	const before = "- b\n  - c\n\nSeparator.\n\n- a\n  - b\n  - c\n"
	tree, blocks := indexOtherRendererVersionOne(t, tx, artifact, before, []struct{ nodeType, text string }{
		{"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"bullet_list", "- c"}, {"paragraph", "c"},
		{"paragraph", "Separator."}, {"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"},
		{"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"},
	})
	nested := blocks[7]
	if _, err := tx.Exec(ctx, `update document_blocks set parent_block_id = null where artifact_id = $1 and block_id = $2`, artifact, nested.ID); err != nil {
		t.Fatal(err)
	}
	list := tree.Children[2].Children[0].Children[1]
	itemB, itemC := list.Children[0], list.Children[1]
	itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
	list.Children = []*pmdoc.Node{itemB}
	tree.Children = []*pmdoc.Node{list}
	pmdoc.EnsureBlockIDs(tree)
	markdown, later := renderedBlocks(t, tree)
	if list.ID() != nested.ID || markdown[later[0].From:later[0].To] != before[nested.From:nested.To] {
		t.Fatalf("the lifted list is %s in %q, want %s with its recorded bytes %q", list.ID(), markdown, nested.ID, before[nested.From:nested.To])
	}
	at := versionOneAt.Add(time.Hour)
	insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, at)
	if counts := planVersion(t, tx, artifact, 2, at, markdown, later).ReadingCounts(); counts != (ReadingCounts{Unknown: 1, Ambiguous: 1}) {
		t.Errorf("version 2 %q counts the readings %+v, want the unparented list Unknown and Ambiguous", markdown, counts)
	}
}

// A write's own read of its rendering stands for the version only where it read exactly the
// version's bytes: a read of other text, or of the same text with other line endings, is not
// shared, and the plan reads the version itself.
func TestASuppliedReadIsSharedOnlyForItsOwnBytes(t *testing.T) {
	t.Parallel()
	const markdown = "After.\n"
	for _, supplied := range []string{markdown, "Before.\n", "After.\r\n"} {
		read, err := pmdoc.ReadVersion(supplied)
		if err != nil {
			t.Fatal(err)
		}
		source := newIndexedSource(2, markdown, read)
		if shared := source.read == read; shared != (supplied == markdown) {
			t.Errorf("a read of %q is shared for %q: %t", supplied, markdown, shared)
		}
		if whole := source.whole(); whole == nil || whole.Markdown != markdown {
			t.Errorf("the version %q is read as %+v", markdown, whole)
		}
	}
}

// Eight times as many siblings permits 24 times the work, not the 64 times a scan per row costs.
func TestPlacingEarlierBlocksIsLinearInTheSiblingCount(t *testing.T) {
	// Not parallel: Growth measures CPU time on the calling thread.
	fixture := func(size int) func() func() {
		var markdown strings.Builder
		for index := range size {
			fmt.Fprintf(&markdown, "item %08d\ncontinued\n\n", index)
		}
		read, err := pmdoc.ReadVersion(markdown.String())
		if err != nil || read == nil || len(read.Blocks) != size {
			t.Fatalf("read %d siblings: %v", size, err)
		}
		source := newIndexedSource(1, markdown.String(), read)
		rows := make(map[string]storedBlock, size)
		chains := make([][]string, size)
		for index := range size {
			id := fmt.Sprint(index)
			rows[id] = storedBlock{sum: source.sum(index), node: id}
			chains[index] = []string{id}
		}
		claims := rowClaims(rows)
		return func() func() {
			earlier := &indexedSource{version: 1, markdown: source.markdown, read: read, sums: source.sums}
			return func() {
				for index, chain := range chains {
					if got, ambiguous := placeEarlier(earlier, rows, claims, chain); ambiguous || got != index {
						t.Fatalf("sibling %d placed at %d, ambiguous %t", index, got, ambiguous)
					}
				}
			}
		}
	}
	growth, small, large := cputest.Growth(3, 8, fixture(1_000), fixture(8_000))
	t.Logf("placement CPU: 8 x 1,000 siblings %s; 8,000 siblings %s; growth %.2f (at most 24)", small, large, growth)
	if growth > 24 {
		t.Fatalf("placing eight times as many siblings costs %.2f times the work, past the linear allowance of 24", growth)
	}
}
