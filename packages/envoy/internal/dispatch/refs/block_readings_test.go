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
	return planVersionHanded(t, tx, artifact, number, at, markdown, blocks, nil)
}

// planVersionHanded is planVersion with read as the whole read a write made of the version's text
// (VersionBlocks.Read).
func planVersionHanded(t *testing.T, tx pgx.Tx, artifact string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock, read *pmdoc.VersionRead) BlockIndexing {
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
		ArtifactID: artifact, Record: record, Number: number, At: at, Markdown: markdown, Blocks: blocks, Read: read,
	})
	if err != nil {
		t.Fatal(err)
	}
	return indexing
}

// bulletSpeller is a fixture's spelling with each {w} the bullet this build writes a list with and
// each {o} the other one, which only another renderer's spelling holds: a list an earlier version
// spells with {o} moves its bytes when this build writes it again, and one spelled with {w} keeps
// them, whichever bullet this build writes.
func bulletSpeller(t *testing.T) func(string) string {
	t.Helper()
	tree, err := pmdoc.ParseRendering("- a\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _ := renderedBlocks(t, tree)
	written := markdown[:1]
	other := map[string]string{"-": "*", "*": "-"}[written]
	if other == "" {
		t.Fatalf("this build writes a list as %q, with neither bullet", markdown)
	}
	return strings.NewReplacer("{w}", written, "{o}", other).Replace
}

// The plan counts each block it compares once: the same, different, unknown where it cannot place
// or read the block's earlier reading, or ambiguous where the block's candidates disagree. A
// respelled block that reads the same counts as the same: a list, a list in a quote that another
// block follows among them (whose node the parser ends on the `>` of the blank line after it), an
// indented list, and a text calling a footnote; a reworded one counts as different. A pass over a
// version no pass indexed is unknown. Each version is read whole, so a list that stood indented on
// its line and now nests an item reads as different, and a slice its parents leave on two nodes
// that read apart is ambiguous. The comparison reads a block's own subtree: a footnote call's
// paragraph reads the same where only its definition's text changes, a change the definition's
// own block takes, and otherwise where the definition is gone or the call's label changes. A
// one-line block that keeps its bytes is not compared (planReadings' byte rule). A read handed to
// the plan (VersionBlocks.Read) changes no answer, and the plan parses no version a read of its
// exact bytes was handed for: it parses both versions it compares with no read, and with a read of
// other bytes, which it does not use, and the earlier one alone with a read of the version it
// indexes. A pass that compares nothing parses nothing.
func TestTheReadingsAPlanCannotMakeAreCounted(t *testing.T) {
	t.Parallel()
	type cut = struct{ nodeType, text string }
	// A list version 1 spells with {o} is one this build writes otherwise, so the plan reads it
	// again; the lists the slice row's version 2 keeps whole are spelled with {w}, and the inner
	// lists the two-blocks row lifts with {o}, whichever bullet this build writes (bulletSpeller).
	spell := bulletSpeller(t)
	relabel := func(node *pmdoc.Node) { node.Attrs.Core = pmdoc.FootnoteAttrs{Label: pmdoc.Some("2")} }
	footnoted := []cut{{"paragraph", "Alpha _beta_ calls[^1]."}, {"footnote_definition", "[^1]: The note."}, {"paragraph", "The note."}}
	for _, row := range []struct {
		name   string
		before string
		cuts   []cut
		after  func(tree *pmdoc.Node)
		skip   bool
		want   ReadingCounts
		// versions is, where set, the version each block of cuts stands at once version 2 is
		// indexed.
		versions []int
	}{
		{
			name:   "a respelled list reads the same",
			before: "{o} a\n{o} b\n\nClosing paragraph.\n",
			cuts:   []cut{{"bullet_list", "{o} a\n{o} b"}, {"paragraph", "a"}, {"paragraph", "b"}, {"paragraph", "Closing paragraph."}},
			after: func(tree *pmdoc.Node) {
				tree.Children[1].Children[0].Text = "Closing paragraph, reworded."
			},
			want: ReadingCounts{Same: 1, Different: 1},
		},
		{
			name:   "a respelled list in a quote that another block follows reads the same",
			before: "> {o} a\n> \n>\n> {o} b\n>\n> Para.\n\nClosing paragraph.\n",
			cuts: []cut{
				{"blockquote", "> {o} a\n> \n>\n> {o} b\n>\n> Para."}, {"bullet_list", "{o} a\n> \n>\n> {o} b"},
				{"paragraph", "a"}, {"paragraph", "b"}, {"paragraph", "Para."}, {"paragraph", "Closing paragraph."},
			},
			after: func(tree *pmdoc.Node) {
				tree.Children[1].Children[0].Text = "Closing paragraph, reworded."
			},
			want: ReadingCounts{Same: 2, Different: 1},
		},
		{
			name:   "a slice its parents leave on two nodes that read apart",
			before: "{o} a\n\n  {w} b\n    {w} c\n{o}   d\n\n    {w} b\n    {w} c\n",
			cuts: []cut{
				{"bullet_list", "{o} a\n\n  {w} b\n    {w} c\n{o}   d\n\n    {w} b\n    {w} c"}, {"paragraph", "a"},
				{"bullet_list", "{w} b\n    {w} c"}, {"paragraph", "b"}, {"bullet_list", "{w} c"}, {"paragraph", "c"},
				{"paragraph", "d"}, {"bullet_list", "{w} b\n    {w} c"}, {"paragraph", "b"}, {"paragraph", "c"},
			},
			after: func(tree *pmdoc.Node) {
				tree.Children = []*pmdoc.Node{tree.Children[0].Children[0].Children[1]}
			},
			want: ReadingCounts{Ambiguous: 1},
		},
		{
			name:   "a block its parents leave on two blocks of its sum",
			before: "{w} a\n\n  {o} b\n    {o} c\n{w}   d\n\n    {o} b\n    {o} c\n",
			cuts: []cut{
				{"bullet_list", "{w} a\n\n  {o} b\n    {o} c\n{w}   d\n\n    {o} b\n    {o} c"}, {"paragraph", "a"},
				{"bullet_list", "{o} b\n    {o} c"}, {"paragraph", "b"}, {"bullet_list", "{o} c"}, {"paragraph", "c"},
				{"paragraph", "d"}, {"bullet_list", "{o} b\n    {o} c"}, {"paragraph", "b"}, {"paragraph", "c"},
			},
			after: func(tree *pmdoc.Node) {
				tree.Children = []*pmdoc.Node{tree.Children[0].Children[0].Children[1]}
			},
			want: ReadingCounts{Ambiguous: 2},
		},
		{
			name:   "a text calling a footnote",
			before: "Alpha _beta_ calls[^1].\n\n[^1]: The note.\n",
			cuts:   footnoted,
			after:  func(*pmdoc.Node) {},
			want:   ReadingCounts{Same: 1},
		},
		{
			name:   "a text calling a footnote whose definition's text changes",
			before: "Alpha _beta_ calls[^1].\n\n[^1]: The note.\n",
			cuts:   footnoted,
			after: func(tree *pmdoc.Node) {
				tree.Children[1].Children[0].Children[0].Text = "The other note."
			},
			want:     ReadingCounts{Same: 1, Different: 2},
			versions: []int{1, 2, 2},
		},
		{
			name:   "a text calling a footnote whose definition is gone",
			before: "Alpha _beta_ calls[^1].\n\n[^1]: The note.\n",
			cuts:   footnoted,
			after: func(tree *pmdoc.Node) {
				tree.Children = tree.Children[:1]
			},
			want: ReadingCounts{Different: 1},
		},
		{
			name:   "a text calling a footnote by another label",
			before: "Alpha _beta_ calls[^1].\n\n[^1]: The note.\n",
			cuts:   footnoted,
			after: func(tree *pmdoc.Node) {
				for _, inline := range tree.Children[0].Children {
					if inline.Type == "footnote_reference" {
						relabel(inline)
					}
				}
				relabel(tree.Children[1])
			},
			want: ReadingCounts{Different: 2},
		},
		{
			name:   "a pass over a version no pass indexed",
			before: "{o} a\n{o} b\n",
			cuts:   []cut{{"bullet_list", "{o} a\n{o} b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			after:  func(*pmdoc.Node) {},
			skip:   true,
			want:   ReadingCounts{Unknown: 1},
		},
		{
			name:   "a list that stood indented on its line",
			before: "  {o} a\n  {o} b\n",
			cuts:   []cut{{"bullet_list", "{o} a\n  {o} b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			after: func(tree *pmdoc.Node) {
				list := tree.Children[0]
				itemA, itemB := list.Children[0], list.Children[1]
				itemA.Children = append(itemA.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemB}})
				list.Children = list.Children[:1]
			},
			want: ReadingCounts{Different: 1},
		},
		{
			name:     "a list that stood indented on its line, respelled",
			before:   "  {o} a\n  {o} b\n",
			cuts:     []cut{{"bullet_list", "{o} a\n  {o} b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			after:    func(*pmdoc.Node) {},
			want:     ReadingCounts{Same: 1},
			versions: []int{1, 1, 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := spell(row.before)
			cuts := make([]cut, len(row.cuts))
			for index, each := range row.cuts {
				cuts[index] = cut{each.nodeType, spell(each.text)}
			}
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "readings-md")
			tree, stored := indexOtherRendererVersionOne(t, tx, artifact, before, cuts)
			row.after(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			number, at := 2, versionOneAt.Add(time.Hour)
			if row.skip {
				insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, at)
				number, at = 3, at.Add(time.Hour)
			}
			insertRenderedVersion(t, tx, artifact, number, markdown, pmdoc.RendererVersion, at)
			other, err := pmdoc.ReadVersion(markdown + "\nA paragraph no version holds.\n")
			if err != nil {
				t.Fatal(err)
			}
			current, err := pmdoc.ReadVersion(markdown)
			if err != nil {
				t.Fatal(err)
			}
			for _, handed := range []struct {
				name   string
				read   *pmdoc.VersionRead
				parses int
			}{
				{"no read", nil, 2},
				{"a read of other bytes", other, 2},
				{"a read of the version it indexes", current, 1},
			} {
				indexing := planVersionHanded(t, tx, artifact, number, at, markdown, blocks, handed.read)
				if counts := indexing.readings; counts != row.want {
					t.Errorf("version %d of %q, written %q, with %s, counts the readings %+v, want %+v", number, before, markdown, handed.name, counts, row.want)
				}
				wantParses := handed.parses
				if row.skip {
					wantParses = 0
				}
				if parses := indexing.Parses(); parses != wantParses {
					t.Errorf("version %d of %q, with %s, parsed %d versions, want %d", number, before, handed.name, parses, wantParses)
				}
			}
			if row.versions == nil {
				return
			}
			if _, won, _, err := IndexBlocks(context.Background(), tx, artifact, number, at, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index version %d: won %t, %v", number, won, err)
			}
			for index, block := range stored {
				if version, _, _, _ := indexedChange(t, tx, artifact, block.ID, number); version != row.versions[index] {
					t.Errorf("version %d of %q leaves the %s %q at version %d, want %d", number, before, cuts[index].nodeType, cuts[index].text, version, row.versions[index])
				}
			}
		})
	}
}

func nestNextItem(list *pmdoc.Node) {
	first, next := list.Children[0], list.Children[1]
	first.Children = append(first.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{next}})
	list.Children = []*pmdoc.Node{first}
}

// While a release rolls, another build writes the next version in its own spelling, rewording one
// paragraph, and then this build writes the one after, rewording another. The other build is the
// switch's engine at an earlier head (refstest's engine spellings), the Go writer of the release
// before the engine, or a hand respelling, and version 2 carries that build's renderer version.
// Each block neither version reworded reads the same in place at every version, so it keeps
// version 1 though its bytes changed twice; each reworded paragraph takes the version that
// reworded it. No block's reading is left unknown. Each row says whether its version 2 respells
// this build's writing, so a row whose other spelling starts or stops doing so fails.
func TestABlockAnotherBuildRespelledKeepsItsVersionAcrossTheNextWrites(t *testing.T) {
	t.Parallel()
	mixed, engineReworded := refstest.EngineSpelling(t, "mixed v1"), refstest.EngineSpelling(t, "mixed v2")
	mixedTree, err := pmdoc.ParseRendering(mixed)
	if err != nil {
		t.Fatal(err)
	}
	mixedDocument, _ := renderedBlocks(t, mixedTree)
	for _, row := range []struct {
		name, before, respelled string
		stamp                   int
		respells                bool
	}{
		{"mixed", mixedDocument, engineReworded, pmdoc.RendererVersion + 1, true},
		{"a quote ending in marker-only lines", "first\n\n> quoted\n>\n> more\n\nClosing paragraph.\n",
			"first\n\n> quoted\n>\n> more\n>\n>\n\nClosing paragraph, reworded.\n", pmdoc.RendererVersion + 1, true},
		// The Go writer of the release before the engine wrote a rule as `---`.
		{"identical rules, Go-written", "first\n\n***\n\nmiddle\n\n***\n\nClosing paragraph.\n",
			"first\n\n---\n\nmiddle\n\n---\n\nClosing paragraph, reworded.\n", pmdoc.RendererVersion - 1, true},
		{"identical lists, switch-written", "first\n\n- x\n- y\n\nmiddle\n\n- x\n- y\n\nClosing paragraph.\n",
			refstest.EngineRowSpelling(t, "corpus identical-lists.md"), pmdoc.RendererVersion + 1, true},
		// The switch's engine writes this quote in this build's bytes, so this row's version 2
		// needs no reading; the hand-respelled quote above covers a changed quote spelling.
		{"a quote ending in marker-only lines, switch-written", "first\n\n> quoted\n>\n> more\n\nClosing paragraph.\n",
			refstest.EngineRowSpelling(t, "corpus a-quote-ending-in-marker-only-lines.md"), pmdoc.RendererVersion + 1, false},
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
			if respells := row.respelled != rendering; respells != row.respells {
				t.Fatalf("the other build's %q respells this build's %q: %t, want %t", row.respelled, rendering, respells, row.respells)
			}
			respelled, placed := pmdoc.PlacedIn(row.respelled, rendering, renderingBlocks)
			if !placed {
				t.Fatalf("the other build's %q is not placed as this build's %q", row.respelled, rendering)
			}
			versionTwoAt := versionOneAt.Add(time.Hour)
			// A version written in this build's bytes needs no reading, so only a respelled one must
			// count some blocks read the same.
			if counts := indexVersion(t, tx, artifact, 2, row.stamp, versionTwoAt, row.respelled, respelled); counts.Unknown != 0 || counts.Ambiguous != 0 || (row.respells && counts.Same == 0) {
				t.Errorf("version 2, the other build's spelling, counts the readings %+v; want no unknown or ambiguous, and some the same where it respells (%t)", counts, row.respells)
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
// shared, and the plan reads the version itself, which reads as its own text either way. The
// plan leaves the caller's read as it was.
func TestASuppliedReadIsSharedOnlyForItsOwnBytes(t *testing.T) {
	t.Parallel()
	const markdown = "After.\n"
	for _, supplied := range []string{markdown, "Before.\n", "After.\r\n"} {
		read, err := pmdoc.ReadVersion(supplied)
		if err != nil {
			t.Fatal(err)
		}
		before := fmt.Sprintf("%+v %v", read.Blocks, read.ReadingDigests())
		source := newIndexedSource(2, markdown, read)
		if shared := source.read == read; shared != (supplied == markdown) {
			t.Errorf("a read of %q is shared for %q: %t", supplied, markdown, shared)
		}
<<<<<<< ours
		whole := source.whole()
		if whole == nil || whole.Markdown != markdown {
||||||| base
		if whole := source.whole(); whole == nil || whole.Markdown != markdown {
=======
		if whole, _ := source.whole(); whole == nil || whole.Markdown != markdown {
>>>>>>> theirs
			t.Errorf("the version %q is read as %+v", markdown, whole)
		} else if len(whole.Blocks) != 1 || markdown[whole.Blocks[0].From:whole.Blocks[0].To] != "After." {
			t.Errorf("a read supplied for %q reads indexed %q as the blocks %+v", supplied, markdown, whole.Blocks)
		}
		if after := fmt.Sprintf("%+v %v", read.Blocks, read.ReadingDigests()); before != after {
			t.Errorf("reading %q changed the caller's read: before %s, after %s", supplied, before, after)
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
