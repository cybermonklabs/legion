package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// indexVersion stores markdown as version number of document artifact, written by renderer
// version stamp at at, indexes blocks for it, and answers how the plan answered the readings it
// compared.
func indexVersion(t *testing.T, tx pgx.Tx, artifact string, number, stamp int, at time.Time, markdown string, blocks []model.ArtifactBlock) ReadingCounts {
	t.Helper()
	counts, _ := indexVersionWithTargets(t, tx, artifact, number, stamp, at, markdown, blocks)
	return counts
}

func indexVersionWithTargets(t *testing.T, tx pgx.Tx, artifact string, number, stamp int, at time.Time, markdown string, blocks []model.ArtifactBlock) (ReadingCounts, []Target) {
	t.Helper()
	insertRenderedVersion(t, tx, artifact, number, markdown, stamp, at)
	counts := planVersion(t, tx, artifact, number, at, markdown, blocks).readings
	moved, won, _, err := IndexBlocks(context.Background(), tx, artifact, number, at, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{})
	if err != nil || !won {
		t.Fatalf("index version %d: won %t, %v", number, won, err)
	}
	return counts, moved
}

// planVersion plans the block index of version number of document artifact, stored already, as
// IndexBlocks would, without writing it.
func planVersion(t *testing.T, tx pgx.Tx, artifact string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock) BlockIndexing {
	t.Helper()
	return planVersionAfter(t, tx, artifact, number, at, markdown, blocks)
}

// planVersionAfter is planVersion with reads as the whole reads earlier writes and indexings made of
// versions of the document (VersionBlocks.Reads).
func planVersionAfter(t *testing.T, tx pgx.Tx, artifact string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock, reads ...*pmdoc.VersionRead) BlockIndexing {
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
		ArtifactID: artifact, Record: record, Number: number, At: at, Markdown: markdown, Blocks: blocks, Reads: reads,
	})
	if err != nil {
		t.Fatal(err)
	}
	return indexing
}

// A missing reading and ambiguous candidates must not be counted as comparisons made. A read
// handed to the plan (VersionBlocks.Reads) changes no answer, and the plan parses no version a read
// of its exact bytes was handed for: it parses both versions it compares with no read, the newer
// one alone with the earlier version's read, both with a read of other bytes, which it does not
// use, and neither with a read of each. A pass that compares nothing parses nothing.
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
			want: ReadingCounts{Ambiguous: 2},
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
			previous := row.before
			if row.skip {
				previous = markdown
			}
			own, err := pmdoc.ReadVersion(previous)
			if err != nil {
				t.Fatal(err)
			}
			other, err := pmdoc.ReadVersion(previous + "\nA paragraph no version holds.\n")
			if err != nil {
				t.Fatal(err)
			}
			current, err := pmdoc.ReadVersion(markdown)
			if err != nil {
				t.Fatal(err)
			}
			for _, handed := range []struct {
				name   string
				reads  []*pmdoc.VersionRead
				parses int
			}{
				{"no read", nil, 2},
				{"the earlier version's read", []*pmdoc.VersionRead{own}, 1},
				{"a read of other bytes", []*pmdoc.VersionRead{other}, 2},
				{"a read of each version", []*pmdoc.VersionRead{current, own}, 0},
			} {
				indexing := planVersionAfter(t, tx, artifact, number, at, markdown, blocks, handed.reads...)
				if counts := indexing.readings; counts != row.want {
					t.Errorf("version %d of %q, written %q, with %s, counts the readings %+v, want %+v", number, row.before, markdown, handed.name, counts, row.want)
				}
				wantParses := handed.parses
				if row.skip {
					wantParses = 0
				}
				if parses := indexing.Parses(); parses != wantParses {
					t.Errorf("version %d of %q, with %s, parsed %d versions, want %d", number, row.before, handed.name, parses, wantParses)
				}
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
		nestNextItem(list)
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
				nestNextItem(list)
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
				nestNextItem(list)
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

func nestNextItem(list *pmdoc.Node) {
	first, next := list.Children[0], list.Children[1]
	first.Children = append(first.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{next}})
	list.Children = []*pmdoc.Node{first}
}

// While a release rolls, a build that writes with the editor's engine writes the next version in
// its own spelling, rewording one paragraph, and then this build writes the one after, rewording
// another. Each block neither version reworded reads the same in place at every version, so it
// keeps version 1 though its bytes changed twice; each reworded paragraph takes the version that
// reworded it. No block's reading is left unknown.
func TestABlockAnotherBuildRespelledKeepsItsVersionAcrossTheNextWrites(t *testing.T) {
	t.Parallel()
	mixed, engineReworded := refstest.EngineSpelling(t, "mixed v1"), refstest.EngineSpelling(t, "mixed v2")
	mixedTree, err := pmdoc.ParseRendering(mixed)
	if err != nil {
		t.Fatal(err)
	}
	mixedDocument, _ := renderedBlocks(t, mixedTree)
	for _, row := range []struct{ name, before, respelled string }{
		{"mixed", mixedDocument, engineReworded},
		{"a quote ending in marker-only lines", "first\n\n> quoted\n>\n> more\n\nClosing paragraph.\n",
			"first\n\n> quoted\n>\n> more\n>\n>\n\nClosing paragraph, reworded.\n"},
		// The switch keeps this build's quote spelling, so the hand-respelled quote above
		// retains coverage of a changed quote spelling that the comparison must read.
		{"identical rules, switch-written", "first\n\n---\n\nmiddle\n\n---\n\nClosing paragraph.\n",
			refstest.EngineRowSpelling(t, "corpus identical-rules.md")},
		{"identical lists, switch-written", "first\n\n- x\n- y\n\nmiddle\n\n- x\n- y\n\nClosing paragraph.\n",
			refstest.EngineRowSpelling(t, "corpus identical-lists.md")},
		{"a quote ending in marker-only lines, switch-written", "first\n\n> quoted\n>\n> more\n\nClosing paragraph.\n",
			refstest.EngineRowSpelling(t, "corpus a-quote-ending-in-marker-only-lines.md")},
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
			indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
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
			// A block the switch wrote in this build's bytes needs no reading, so only a respelled
			// version must count some blocks read the same.
			respells := row.respelled != rendering
			if counts := indexVersion(t, tx, artifact, 2, pmdoc.RendererVersion+1, versionTwoAt, row.respelled, respelled); counts.Unknown != 0 || counts.Ambiguous != 0 || (respells && counts.Same == 0) {
				t.Errorf("version 2, the engine's spelling, counts the readings %+v; want no unknown or ambiguous, and some the same where it respells (%t)", counts, respells)
			}

			first := reword("first", "first, again")
			thisBuild, thisBuildBlocks := renderedBlocks(t, tree)
			versionThreeAt := versionTwoAt.Add(time.Hour)
			if counts := indexVersion(t, tx, artifact, 3, pmdoc.RendererVersion, versionThreeAt, thisBuild, thisBuildBlocks); counts.Unknown != 0 || counts.Ambiguous != 0 || counts.Same == 0 {
				t.Errorf("version 3, this build's spelling, counts the readings %+v; want no unknown or ambiguous and some the same", counts)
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
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "skipped-md")
	tree, err := pmdoc.ParseRendering("- a\n- b\n\nClosing paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, blocks := renderedBlocks(t, tree)
	indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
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
			nestNextItem(tree.Children[0])
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "genuine-md")
			tree, err := pmdoc.ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			markdown, blocks := renderedBlocks(t, tree)
			indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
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
			if counts := indexVersion(t, tx, artifact, 2, pmdoc.RendererVersion+1, at, later, laterBlocks); counts.Different == 0 || counts.Unknown != 0 || counts.Ambiguous != 0 {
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
// that block's too, and the plan counts it Ambiguous rather than reading the top-level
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
	nestNextItem(list)
	tree.Children = []*pmdoc.Node{list}
	pmdoc.EnsureBlockIDs(tree)
	markdown, later := renderedBlocks(t, tree)
	if list.ID() != nested.ID || markdown[later[0].From:later[0].To] != before[nested.From:nested.To] {
		t.Fatalf("the lifted list is %s in %q, want %s with its recorded bytes %q", list.ID(), markdown, nested.ID, before[nested.From:nested.To])
	}
	at := versionOneAt.Add(time.Hour)
	insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, at)
	if counts := planVersion(t, tx, artifact, 2, at, markdown, later).readings; counts != (ReadingCounts{Ambiguous: 1}) {
		t.Errorf("version 2 %q counts the readings %+v, want the unparented list Ambiguous", markdown, counts)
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
		if whole, _ := source.whole(); whole == nil || whole.Markdown != markdown {
			t.Errorf("the version %q is read as %+v", markdown, whole)
		}
	}
}

// Placing every one of eight times as many siblings may count at most twelve times the visits:
// linear growth with half again for larger maps, not the 64 times a scan per row costs.
func TestPlacingEarlierBlocksIsLinearInTheSiblingCount(t *testing.T) {
	t.Parallel()
	visits := func(size int) int {
		var markdown strings.Builder
		for index := range size {
			fmt.Fprintf(&markdown, "item %08d\ncontinued\n\n", index)
		}
		read, err := pmdoc.ReadVersion(markdown.String())
		if err != nil || read == nil || len(read.Blocks) != size {
			t.Fatalf("read %d siblings: %v", size, err)
		}
		earlier := newIndexedSource(1, markdown.String(), read)
		rows := make(map[string]storedBlock, size)
		for index := range size {
			id := fmt.Sprint(index)
			rows[id] = storedBlock{sum: earlier.sum(index), node: id}
		}
		claims := rowClaims(rows)
		for index := range size {
			if got, ambiguous := placeEarlier(earlier, rows, claims, []string{fmt.Sprint(index)}); ambiguous || got != index {
				t.Fatalf("sibling %d of %d placed at %d, ambiguous %t", index, size, got, ambiguous)
			}
		}
		return earlier.visits
	}
	small, large := visits(1_000), visits(8_000)
	growth := float64(large) / float64(small)
	t.Logf("placement visits: 1,000 siblings %d; 8,000 siblings %d; growth %.2f (at most 12)", small, large, growth)
	if growth > 12 {
		t.Fatalf("placing eight times as many siblings counts %.2f times the visits, past 12", growth)
	}
}

func TestSameSumSiblingsWithDifferentReadingsStayAmbiguous(t *testing.T) {
	t.Parallel()
	const markdown = "- a\n\n  * b\n    * c\n-   d\n\n    * b\n    * c\n"
	read, err := pmdoc.ReadVersion(markdown)
	if err != nil || read == nil {
		t.Fatal(err)
	}
	const first, second = 2, 7
	left, right := read.Blocks[first], read.Blocks[second]
	if left.Parent != right.Parent || markdown[left.From:left.To] != markdown[right.From:right.To] ||
		read.SameReading(first, read, second) {
		t.Fatal("the two sibling lists must have identical bytes but different readings")
	}
	source := newIndexedSource(1, markdown, read)
	rows := map[string]storedBlock{
		"outer":  {sum: source.sum(0), node: "outer"},
		"first":  {sum: source.sum(first), node: "first", parent: "outer"},
		"second": {sum: source.sum(second), node: "second", parent: "outer"},
	}
	claims := rowClaims(rows)
	for _, id := range []string{"first", "second"} {
		if at, ambiguous := placeEarlier(source, rows, claims, []string{"outer", id}); at != -1 || !ambiguous {
			t.Errorf("%s placed at %d, ambiguous %t; equal sums cannot replace the different readings", id, at, ambiguous)
		}
	}
}
