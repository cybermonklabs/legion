package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type storedEdit struct {
	name, markdown  string
	damage, changes []func(*pmdoc.Node) *pmdoc.Node
	refuses         string
	excuses         int
}

func spreadSecondItem(tree *pmdoc.Node) *pmdoc.Node {
	item := tree.Children[0].Children[1]
	attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
	attrs.Spread = pmdoc.Some(true)
	item.Attrs.Core = attrs
	return tree
}

func deleteSecondBlock(tree *pmdoc.Node) *pmdoc.Node {
	tree.Children = slices.Delete(tree.Children, 1, 2)
	return tree
}

var storedEdits = []storedEdit{
	{name: "a changed word", markdown: "One.\n\nTwo.\n", changes: changesOf(replaceRun("Two", "Three"))},
	{name: "a list item that a page spread", markdown: "- one\n- two\n\nBody.\n", damage: changesOf(spreadSecondItem), changes: changesOf(replaceRun("Body", "Text")), excuses: 1},
	{name: "a list item that the edit spreads", markdown: "- one\n- two\n\nBody.\n", changes: changesOf(spreadSecondItem), refuses: "reads back otherwise"},
	{name: "a task that loses its words", markdown: "- [ ] Done\n\nBody.\n", changes: changesOf(deleteRun("Done")), refuses: "a task item reads back as a plain list item"},
	{name: "HTML that an edit brings to the start", markdown: "Intro.\n\nfoo <div>x</div> bar\n", changes: changesOf(deleteRun("foo ")), refuses: "cannot be read back"},
	{name: "HTML that stood at the start before", markdown: "Intro.\n\nfoo <div>x</div> bar\n\nBody.\n", damage: changesOf(deleteRun("foo ")), changes: changesOf(replaceRun("Body", "Text")), excuses: 1},
	{
		name: "HTML in a cell beside a spread item", markdown: "- one\n- two\n\n| a | b |\n| --- | --- |\n| foo <div>x</div> | y |\n\nBody.\n",
		damage: changesOf(spreadSecondItem, deleteRun("foo ")), changes: changesOf(replaceRun("Body", "Text")), excuses: 2,
	},
	{
		name: "one of two refused blocks goes", markdown: "- one\n- two\n\nfoo <div>x</div> bar\n\nqux <p>y</p> end\n",
		damage: changesOf(spreadSecondItem, deleteRun("foo "), deleteRun("qux ")), changes: changesOf(deleteSecondBlock), excuses: 2,
	},
	{name: "a footnote's text", markdown: "One.[^1]\n\n[^1]: Note.\n", changes: changesOf(replaceRun("Note", "Word"))},
	{name: "a footnote whose definition goes", markdown: "One.[^1]\n\n[^1]: Note.\n", changes: changesOf(deleteSecondBlock), refuses: "reads back"},
}

func changesOf(changes ...func(*pmdoc.Node) *pmdoc.Node) []func(*pmdoc.Node) *pmdoc.Node {
	return changes
}

func (e storedEdit) trees(t *testing.T) (before, after *pmdoc.Node) {
	t.Helper()
	before = parsedWithIDs(t, e.markdown)
	for _, damage := range e.damage {
		before = damage(before)
	}
	after = before.Clone()
	for _, change := range e.changes {
		after = change(after)
	}
	return before, after
}

func writtenBy(t *testing.T, codec doctext.Codec, tree *pmdoc.Node) string {
	t.Helper()
	markdown, err := newCodecText(t.Context(), codec).Write(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

func describedVerdict(verdict pmdoc.StoredVerdict, markdown string) string {
	return fmt.Sprintf("refused %v at %q, excused %v, known %t with %+v", verdict.Refusal, verdict.Block, verdict.Excused, verdict.Reading.Known(), verdict.Reading.Size(markdown))
}

func TestACodecJudgesStoredTextAsTheServersCodeDoes(t *testing.T) {
	t.Parallel()
	for _, edit := range storedEdits {
		t.Run(edit.name, func(t *testing.T) {
			t.Parallel()
			before, after := edit.trees(t)
			previous, markdown := writtenBy(t, doctext.Go(), before), writtenBy(t, doctext.Go(), after)
			want, err := pmdoc.RefuseMisreadStored(before, previous, after, markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if (want.Refusal != nil) != (edit.refuses != "") || want.Refusal != nil && !strings.Contains(want.Refusal.Error(), edit.refuses) || len(want.Excused) != edit.excuses {
				t.Fatalf("the server's code says %s, want a refusal with %q and %d excused blocks", describedVerdict(want, markdown), edit.refuses, edit.excuses)
			}
			text := newCodecText(t.Context(), doctext.Go())
			got, err := pmdoc.RefuseMisreadStoredBy(text, before, previous, after, markdown)
			if err != nil || describedVerdict(got, markdown) != describedVerdict(want, markdown) {
				t.Errorf("the codec says %s (%v), want %s", describedVerdict(got, markdown), err, describedVerdict(want, markdown))
			}
			read, err := text.reading(markdown)
			if measured := pmdoc.MeasureDocument(markdown); err != nil || read.size != measured {
				t.Errorf("the codec measures %+v (%v), want %+v", read.size, err, measured)
			}
		})
	}
}

func judgedBy(ctx context.Context, codec doctext.Codec, before *pmdoc.Node, previous string, after *pmdoc.Node, markdown string) ([]pmdoc.StoredMisread, error) {
	write := batchWrite{codec: codec, batch: editBatch{beforeTree: before, operations: 1}}
	was, written := renderedTree{tree: before, markdown: previous}, renderedTree{tree: after, markdown: markdown}
	return judgeWrittenTree(ctx, growthOf(was, written, nil), nil, written, &write)
}

func TestAWriteJudgesItsTextThroughTheCodecThatWroteIt(t *testing.T) {
	t.Parallel()
	edit := storedEdit{markdown: "- one\n- two\n\nSee [x] here.\n", damage: changesOf(spreadSecondItem), changes: changesOf(replaceRun("here", "there"))}
	before, after := edit.trees(t)
	codec := doctexttest.Respelled()
	previous, markdown := writtenBy(t, codec, before), writtenBy(t, codec, after)
	if !strings.Contains(markdown, `\[x]`) {
		t.Fatalf("the codec wrote %q, want its own spelling", markdown)
	}
	var read []string
	reads := codec.ReadFunc
	codec.ReadFunc = func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		for _, piece := range pieces {
			read = append(read, piece.Markdown)
		}
		return reads(ctx, pieces)
	}
	excused, err := judgedBy(t.Context(), codec, before, previous, after, markdown)
	if want := []pmdoc.StoredMisread{{Block: before.Children[0].Children[1].ID(), Kind: "list_item spread"}}; err != nil || !slices.Equal(excused, want) {
		t.Errorf("the write excused %v (%v), want %v", excused, err, want)
	}
	if want := []string{markdown, previous}; !slices.Equal(read, want) {
		t.Errorf("the codec read %q, want each of %q one time", read, want)
	}
}

func TestAWriteEndsInTheErrorOfACodecThatGivesNoAnswer(t *testing.T) {
	t.Parallel()
	before, after := storedEdits[0].trees(t)
	previous, markdown := writtenBy(t, doctext.Go(), before), writtenBy(t, doctext.Go(), after)
	_, err := judgedBy(t.Context(), doctexttest.Failing(doctext.ErrUnavailable), before, previous, after, markdown)
	var tooLarge *renderingRefusal
	if !errors.Is(err, doctext.ErrUnavailable) || errors.As(err, &tooLarge) || isEditRefusal(err) {
		t.Errorf("the write ended in %v, want %v and no refusal", err, doctext.ErrUnavailable)
	}
}
