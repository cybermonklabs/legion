package refs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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

// planVersion stores markdown as version number of document artifact, written by renderer
// version stamp at at, and plans its block index as IndexBlocks would, without writing it.
func planVersion(t *testing.T, tx pgx.Tx, artifact string, number, stamp int, at time.Time, markdown string, blocks []model.ArtifactBlock) BlockIndexing {
	t.Helper()
	ctx := context.Background()
	insertRenderedVersion(t, tx, artifact, number, markdown, stamp, at)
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

// A block whose earlier reading the plan cannot place, or cannot read in place, keeps the byte
// rule, and the plan counts it as unknown rather than as a comparison made: a slice its parents
// leave on two nodes that read apart, a text that calls a footnote, whose reading depends on
// definitions outside it, and a list that stood indented on its line, whose items alone take other
// content columns. A respelled block that reads the same counts as the same, a list in a quote
// that another block follows among them, whose node the parser ends on the `>` of the blank line
// after it (ownEnd), and a respelled list read through a version no pass indexed that respelled
// it; and a reworded one counts as different.
func TestTheReadingsAPlanCannotMakeAreCounted(t *testing.T) {
	t.Parallel()
	type cut = struct{ nodeType, text string }
	// A list version 1 spells with {o} is one this build writes otherwise, so the plan reads it
	// again; the lists the slice row's version 2 keeps whole are spelled with {w} (bulletSpeller).
	spell := bulletSpeller(t)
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
			want: ReadingCounts{Unknown: 1, Ambiguous: 1},
		},
		{
			name:   "a text calling a footnote",
			before: "Alpha _beta_ calls[^1].\n\n[^1]: The note.\n",
			cuts:   []cut{{"paragraph", "Alpha _beta_ calls[^1]."}, {"footnote_definition", "[^1]: The note."}, {"paragraph", "The note."}},
			after:  func(*pmdoc.Node) {},
			want:   ReadingCounts{Unknown: 1},
		},
		{
			name:   "a respelled list read through a version no pass indexed",
			before: "{o} a\n{o} b\n",
			cuts:   []cut{{"bullet_list", "{o} a\n{o} b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			after:  func(*pmdoc.Node) {},
			skip:   true,
			want:   ReadingCounts{Same: 1},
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
			want: ReadingCounts{Unknown: 1},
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
			tree, _ := indexOtherRendererVersionOne(t, tx, artifact, before, cuts)
			row.after(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			number, at := 2, versionOneAt.Add(time.Hour)
			if row.skip {
				insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, at)
				number, at = 3, at.Add(time.Hour)
			}
			if counts := planVersion(t, tx, artifact, number, pmdoc.RendererVersion, at, markdown, blocks).ReadingCounts(); counts != row.want {
				t.Errorf("version %d of %q, written %q, counts the readings %+v, want %+v", number, before, markdown, counts, row.want)
			}
		})
	}
}

func TestSuppliedSyntaxMustBeOfTheIndexedBytes(t *testing.T) {
	t.Parallel()
	const markdown = "After.\n"
	for _, supplied := range []string{markdown, "Before.\n", "After.\r\n"} {
		_, syntax, err := pmdoc.ParseRenderingWithSyntax(supplied)
		if err != nil {
			t.Fatal(err)
		}
		before := syntaxJSON(syntax)
		source := newIndexedSource(2, markdown, &SourceSyntax{Markdown: supplied, Tree: syntax})
		node, err := readNow(source, []model.ArtifactBlock{{ID: "p", From: 0, To: len(markdown) - 1}}, []int{-1}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if node == nil || pmdoc.SyntaxText(node) != "After." {
			t.Errorf("syntax supplied for %q reads indexed %q as %s", supplied, markdown, syntaxJSON(node))
		}
		if used := source.syntax != nil; used != (supplied == markdown) {
			t.Errorf("syntax supplied for %q was reused for indexed %q: %t", supplied, markdown, used)
		}
		if after := syntaxJSON(syntax); before != after {
			t.Errorf("reading %q changed the caller's syntax tree: before %s, after %s", supplied, before, after)
		}
	}
}
