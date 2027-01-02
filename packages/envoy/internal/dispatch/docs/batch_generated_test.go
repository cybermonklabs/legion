package docs

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var generatedBlocks = []string{
	"# alpha beta", "### gamma", "alpha **beta** gamma `one`", "beta [one two](https://example.com/a) alpha *gamma* end.",
	"https://example.com/b alpha ~~beta~~ é😀 up", "one", "```\nalpha\nbeta\n```", "- alpha\n- **beta** one\n  - alpha two", "- [ ] one two\n- [x] alpha",
	"1. alpha\n2. two\n\n   gamma", "| alpha | one |\n| --- | --- |\n| **beta** two | gamma |\n| one | alpha |", "> alpha\n>\n> beta one",
	":::callout{#c1 kind=\"note\" title=\"T\"}\nalpha one\n\n*beta*\n:::",
	":::ask{#q1 urgency=\"med\" multiple=\"false\"}\ngamma?\n\n- one: alpha\n- two: beta\n:::",
}

type batchGen struct {
	*rand.Rand
	named int
}

func (g *batchGen) one(from ...string) string { return from[g.IntN(len(from))] }

func (g *batchGen) id() string {
	g.named++
	return fmt.Sprintf("b%d", g.named)
}

func (g *batchGen) words() string {
	return g.one("alpha", "beta two", "é gamma", "**one** end.", "`gamma` alpha", "[two](https://example.com/a)")
}

func (g *batchGen) blocks(count int) string {
	blocks := slices.Clone(generatedBlocks)
	g.Shuffle(len(blocks), func(i, j int) { blocks[i], blocks[j] = blocks[j], blocks[i] })
	return strings.NewReplacer("#c1", "#"+g.id(), "#q1", "#"+g.id()).Replace(strings.Join(blocks[:count], "\n\n") + "\n")
}

func (g *batchGen) largeBlock() string {
	var out strings.Builder
	parts := 5 + g.IntN(5)
	if g.IntN(2) == 0 {
		out.WriteString("| alpha | one |\n| --- | --- |\n")
		for range parts {
			fmt.Fprintf(&out, "| %s | %s |\n", g.words(), g.one("one", "`alpha` two", "`a\\\\\\|b` beta", g.words()))
		}
		return out.String()
	}
	fmt.Fprintf(&out, "::::callout{#%s kind=\"note\" title=\"T\"}\n", g.id())
	for range parts {
		fmt.Fprintf(&out, "%s\n\n", g.one(g.words(), g.words(), g.words(), "- alpha\n- "+g.words(), "1. one\n2. two", "> gamma", "```\n:::\nalpha\n```", "| alpha | one |\n| --- | --- |\n| gamma | two |"))
	}
	out.WriteString("::::\n")
	return out.String()
}

func (g *batchGen) document(t *testing.T) *pmdoc.Node {
	t.Helper()
	markdown := g.blocks(4 + g.IntN(8))
	if g.IntN(3) == 0 {
		markdown = "alpha one\n\n" + g.largeBlock() + "\nbeta two\n"
	}
	tree, err := pmdoc.ParseWithBlockIDs(markdown, g.id)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case slices.Contains([]string{"paragraph", "table_row", "table_cell"}, node.Type) && g.IntN(40) == 0:
			node.SetID("repeated")
		case node.ID() != "" && !pmdoc.IsTypedBlock(node.Type) && g.IntN(20) == 0:
			node.Attrs.BlockID = pmdoc.Attr[string]{}
		case node.Type == "text" && g.IntN(12) == 0:
			attrs := pmdoc.RecordMarkAttrs{ID: pmdoc.Some(g.one("m1", "m2", "m3")), By: pmdoc.Some("user:alice")}
			node.Marks = append(node.Marks, pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: attrs}})
		}
		return node.Type != "code_block"
	})
	return tree
}

func (g *batchGen) quoteOf(tree *pmdoc.Node) string {
	texts := []string{g.words()}
	for _, block := range tree.Children {
		if block.Type == "table" || block.Type == "callout" {
			texts = append(texts, pmdoc.QuotableText(block))
		}
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if len(node.Children) > 0 && node.Children[0].Type == "text" {
			texts = append(texts, pmdoc.TextContent(node))
		}
		return true
	})
	whole := g.one(texts...)
	chars := []rune(whole)
	from := g.IntN(len(chars))
	part := string(chars[from : from+1+g.IntN(len(chars)-from)])
	return g.one(whole, whole, whole, part, part, part, part+" ", "**"+part+"**", "# "+whole, "- "+whole, "["+part+"](https://example.com/a)")
}

func (g *batchGen) idOf(tree *pmdoc.Node, nodeType string) string {
	ids := []string{"absent"}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" && (nodeType == "" || node.Type == nodeType) {
			ids = append(ids, node.ID())
		}
		return true
	})
	return g.one(ids...)
}

func (g *batchGen) operation(tree *pmdoc.Node) model.EditOp {
	op := model.EditOp{Op: g.one("replace", "replace", "replace", "replace", "insert", "insert", "delete", "move", "retype", "delete_row", "delete_row", "delete_column", "delete_column")}
	switch op.Op {
	case "replace":
		op.Find = g.quoteOf(tree)
		op.With = g.one("", g.words(), g.words(), g.words(), " "+g.words()+" ", g.words()+"\\\n"+g.words(),
			g.words()+"\n\n"+g.blocks(1), "- "+g.words(), "[x] "+g.words(), "## "+g.words(), g.words()+"[^1]")
	case "insert":
		op.Markdown = g.one(g.blocks(1), g.blocks(2), "| x | y |", "- "+g.words(), "[^1]: "+g.words())
		if g.IntN(4) == 0 {
			op.Into = "block:" + g.idOf(tree, "callout")
		}
	case "delete":
		if op.Find = g.quoteOf(tree); g.IntN(2) == 0 {
			op.Find, op.Block = "", g.idOf(tree, g.one("", "paragraph", "list_item"))
		}
	case "move":
		op.Block = g.idOf(tree, g.one("", "paragraph", "list_item"))
	case "retype":
		op.Block, op.Type, op.Attributes = g.idOf(tree, "paragraph"), "callout", model.EditAttributes{"kind": json.RawMessage(`"note"`)}
	default:
		op.Block, op.Index = g.idOf(tree, "table"), json.RawMessage(strconv.Itoa(g.IntN(4)))
	}
	if op.Op == "move" || op.Op == "insert" && op.Into == "" {
		op.After = g.one("start", "end", "block:"+g.idOf(tree, ""), "block:"+g.idOf(tree, "list_item"), "heading:"+g.quoteOf(tree), g.quoteOf(tree))
		if g.IntN(2) == 0 {
			op.After, op.Before = "", op.After
		}
	}
	if (op.Find != "" || op.After+op.Before != "") && g.IntN(3) == 0 {
		op.Occurrence = new(g.IntN(3))
	}
	return op
}

var mintedBlockID = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func describedBatch(batch editBatch, err error) string {
	var out strings.Builder
	for reason := err; reason != nil; reason = errors.Unwrap(reason) {
		fmt.Fprintf(&out, "%T: %v\n", reason, reason)
	}
	if err == nil {
		pmdoc.Walk(batch.tree, func(node *pmdoc.Node) bool {
			fmt.Fprintf(&out, "%s %+v %q %+v holds %d\n", node.Type, node.Attrs, node.Text, node.Marks, len(node.Children))
			return true
		})
		fmt.Fprintf(&out, "unchanged %v of %d, linked %t\n", batch.unchanged, batch.operations, batch.linked)
		fmt.Fprintf(&out, "wrote %v\nremoved %+v\nmoved %v\n", batch.written, batch.removedMarks, batch.moveBlocks)
	}
	fresh := map[string]string{}
	return mintedBlockID.ReplaceAllStringFunc(out.String(), func(id string) string {
		if fresh[id] == "" {
			fresh[id] = fmt.Sprintf("fresh%d", len(fresh)+1)
		}
		return fresh[id]
	})
}

func onADocumentOfItsOwn(tree *batchTree, _ model.EditOp) error {
	*tree = batchTree{node: tree.node.Clone(), footnotes: tree.footnotes, wrote: tree.wrote}
	return nil
}

func TestABatchAnswersAsWhereEachOperationReadsADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	done := map[string]int{}
	for seed := range uint64(400) {
		requireBatchLikeOneOnDocumentsOfItsOwn(t, seed, done)
	}
	t.Logf("operations done, and batches refused: %v", done)
	if spared := done["never read whole"] - done["reads nothing back"]; spared < 20 {
		t.Errorf("the changed blocks answered for the whole document in %d batches, too few to compare", spared)
	}
	for _, name := range []string{"replace", "insert", "delete", "move", "retype", "delete_row", "delete_column", "refused", "changed blocks read back"} {
		if done[name] < 20 {
			t.Errorf("%s: %d, too few to compare", name, done[name])
		}
	}
}

func requireBatchLikeOneOnDocumentsOfItsOwn(t *testing.T, seed uint64, done map[string]int) {
	t.Helper()
	g := &batchGen{Rand: rand.New(rand.NewPCG(20261231, seed))}
	tree := g.document(t)
	started := tree.Clone()
	var ops []model.EditOp
	apart := func(ops []model.EditOp, backs *blockReadBacks) (editBatch, error) {
		return runBatch(newBatchTree(started.Clone()), ops, onADocumentOfItsOwn, backs, notInTransaction)
	}
	latest := started
	for range 1 + g.IntN(8) {
		op := g.operation(latest)
		batch, err := apart(append(slices.Clone(ops), op), nil)
		if err != nil && g.IntN(12) > 0 {
			continue
		}
		if ops = append(ops, op); err != nil {
			break
		}
		latest = batch.tree
	}
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatalf("seed %d: the generated document is not valid: %v", seed, err)
	}
	described, _ := json.Marshal(ops)
	same := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("seed %d: %s of %s answers\n%s\nwant\n%s", seed, what, described, got, want)
		}
		if !tree.EqualWithBlockIDs(started) {
			t.Fatalf("seed %d: %s of %s changed the document it started from", seed, what, described)
		}
	}
	type heldTree struct{ node, copied *pmdoc.Node }
	var trees []heldTree
	holdTree := func(tree *batchTree, _ model.EditOp) error {
		trees = append(trees, heldTree{tree.node, tree.node.Clone()})
		return nil
	}
	batch, err := runBatch(newBatchTree(tree), ops, holdTree, nil, notInTransaction)
	for index, held := range trees {
		if !held.node.EqualWithBlockIDs(held.copied) {
			t.Fatalf("seed %d: an operation of %s changed the document before operation %d", seed, described, index)
		}
	}
	same("a batch that reads nothing back", describedBatch(batch, err), describedBatch(apart(ops, nil)))
	want, wantErr := apart(ops, newBlockReadBacks())
	start := validatedBatchTree(valid)
	start.rendered = renderingThatReadsBack(t, valid)
	batch, err = runBatch(start, ops, nil, newBlockReadBacks(), notInTransaction)
	same("a batch of a document that is known to read back", describedBatch(batch, err), describedBatch(want, wantErr))
	if err == nil && batch.kept.Tree == nil {
		done["never read whole"]++
	}
	edited, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
	if err != nil {
		t.Fatal(err)
	}
	batch, err = runBatch(edited, ops, nil, newBlockReadBacks(), notInTransaction)
	if err == nil && batch.kept.Tree == nil {
		done["reads nothing back"]++
	}
	if same("a batch", describedBatch(batch, err), describedBatch(want, wantErr)); err != nil {
		done["refused"]++
		return
	}
	batch, err = settleBatchTree(batch)
	if same("the settled batch", describedBatch(batch, err), describedBatch(settleBatchTree(want))); err != nil {
		done["refused"]++
		return
	}
	settled, err := pmdoc.ValidateDocument(batch.tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, err := settled.RenderWithBlockOffsets()
	if err != nil {
		t.Fatal(err)
	}
	whole := batch
	whole.distinctIDs = false
	same("the read-back of", batch.readBack(batch.tree, markdown, offsets), whole.readBack(batch.tree, markdown, offsets))
	if batch.distinctIDs {
		done["changed blocks read back"]++
	}
	for _, op := range ops {
		done[op.Op]++
	}
}

func renderingThatReadsBack(t *testing.T, valid pmdoc.ValidDocument) *pmdoc.RenderedDocument {
	t.Helper()
	markdown, offsets, layout, err := valid.RenderWithLayout()
	if err != nil {
		return nil
	}
	verdict, err := pmdoc.RefuseMisreadStored(nil, "", valid.Node(), markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &pmdoc.RenderedDocument{
		Tree: valid.Node(), Markdown: markdown, Offsets: offsets, Layout: layout.WithReading(verdict.Reading), Schema: pmdoc.ServedSchema(),
	}
}

func TestAnEditAfterAReplacementWithoutAnIDIsPlacedByTheNewSizes(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("alpha beta gamma delta epsilon\n\nlast words\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].SetID("p1")
	tree.Children[1].SetID("p2")
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	ops := []model.EditOp{
		{Op: "retype", Block: "p1", Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}},
		{Op: "replace", Find: "beta", With: "one\n\ntwo"},
		{Op: "replace", Find: "delta", With: "three\n\nfour"},
		{Op: "replace", Find: "last", With: "final"},
	}
	want := describedBatch(runBatch(newBatchTree(tree.Clone()), ops, onADocumentOfItsOwn, newBlockReadBacks(), notInTransaction))
	batch, err := runBatch(validatedBatchTree(valid), ops, nil, newBlockReadBacks(), notInTransaction)
	if err != nil {
		t.Fatal(err)
	}
	if got := describedBatch(batch, err); got != want {
		t.Errorf("the batch answers\n%s\nwant what it answers where each change reads the whole document\n%s", got, want)
	}
	if last := pmdoc.TextContent(batch.tree.Children[len(batch.tree.Children)-1]); last != "final words" {
		t.Errorf("the last paragraph reads %q", last)
	}
}

func TestABlockThatABatchDeletesAndWritesAgainCountsAsNew(t *testing.T) {
	t.Parallel()
	const again = ":::callout{#c1 kind=\"note\" title=\"C\"}\nalpha\n:::"
	tree, err := pmdoc.Parse(":::callout{#o1 kind=\"note\" title=\"O\"}\nfirst\n:::\n\n" + again + "\n\nlast\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[2].SetID("p3")
	ops := []model.EditOp{{Op: "delete", Block: "c1"}, {Op: "insert", Into: "block:o1", Markdown: again}, {Op: "delete", Block: "o1"}}
	want := describedBatch(runBatch(newBatchTree(tree.Clone()), ops, onADocumentOfItsOwn, newBlockReadBacks(), notInTransaction))
	batch, err := runBatch(newBatchTree(tree), ops, nil, newBlockReadBacks(), notInTransaction)
	if err != nil {
		t.Fatal(err)
	}
	if got := describedBatch(batch, err); got != want {
		t.Errorf("the batch answers\n%s\nwant what it answers where each change reads the whole document\n%s", got, want)
	}
	var blocks []string
	for _, block := range batch.tree.Children {
		blocks = append(blocks, block.Type+" "+block.ID()+" "+pmdoc.TextContent(block))
	}
	if want := []string{"callout c1 alpha", "paragraph p3 last"}; !slices.Equal(blocks, want) {
		t.Errorf("the document holds the blocks %q, want %q", blocks, want)
	}
}

func TestAReplacementLeavesARepeatedIDToTheBlockThatStillHasIt(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"Zero.\n\nalpha\n", "alpha\n\nZero.\n"} {
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		tree.Children[0].SetID("p")
		tree.Children[1].SetID("p")
		batch, err := runBatch(newBatchTree(tree), []model.EditOp{{Op: "replace", Find: "alpha", With: "one\n\ntwo"}}, nil, nil, notInTransaction)
		if err != nil {
			t.Fatal(err)
		}
		var holders []string
		for _, block := range batch.tree.Children {
			if block.ID() == "p" {
				holders = append(holders, block.Children[0].Text)
			}
		}
		if !slices.Equal(holders, []string{"Zero."}) {
			t.Errorf("after the replacement in %q the id stands on %q, want it on the other paragraph alone", markdown, holders)
		}
	}
}

func TestTheIDsOfManyWrittenBlocksAreReadOnce(t *testing.T) {
	t.Parallel()
	const many = 400
	written := &pmdoc.Node{Type: "doc"}
	for index := range many {
		block := &pmdoc.Node{Type: "paragraph"}
		block.SetID(fmt.Sprintf("p%d", index))
		written.Children = append(written.Children, block)
	}
	read := 0
	held := func(blocks []*pmdoc.Node) iter.Seq[*pmdoc.Node] {
		return func(yield func(*pmdoc.Node) bool) {
			for _, block := range blocks {
				if read++; !yield(block) {
					return
				}
			}
		}
	}
	if !nameEach(held(written.Children), written) {
		t.Error("the blocks that were written are not found")
	}
	if read > many {
		t.Errorf("%d blocks were read to find %d ids", read, many)
	}
	if nameEach(held(written.Children[:many-1]), written) {
		t.Error("a written block that is missing is not noticed")
	}
}

func TestTheSpaceBeforeAReplacementGoesWhereAnImageHasTheIDOfItsParagraph(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("alpha ![x](https://example.com/x.png) beta gamma\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].SetID("p1")
	tree.Children[0].Children[1].SetID("p1")
	batch, err := runBatch(newBatchTree(tree), []model.EditOp{{Op: "replace", Find: "beta", With: "- one"}}, nil, nil, notInTransaction)
	if err != nil {
		t.Fatal(err)
	}
	first := batch.tree.Children[0]
	if last := first.Children[len(first.Children)-1]; last.Type != "image" {
		t.Errorf("the paragraph before the list ends with %s %q, want it to end with its image", last.Type, last.Text)
	}
}

func TestABlockMovedToItsOwnPlaceBehindADeletedOneIsNamed(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Before.\n\nDeleted.\n\nMoved.\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	for index, id := range []string{"before", "deleted", "moved", "after"} {
		tree.Children[index].SetID(id)
	}
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
	if err != nil {
		t.Fatal(err)
	}
	batch, err := runBatch(start, []model.EditOp{{Op: "delete", Block: "deleted"}, {Op: "move", Block: "moved", After: "block:before"}}, nil, nil, notInTransaction)
	if err != nil {
		t.Fatal(err)
	}
	_, written, err := batch.outcome(2)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, err := written.RenderWithBlockOffsets()
	if err != nil {
		t.Fatal(err)
	}
	if answer := batch.readBack(written.Node(), markdown, offsets); !strings.Contains(answer, "moved paragraph: moved after before") {
		t.Errorf("the answer is %q, want it to name the block that the edit moved", answer)
	}
}

func TestAReplacementByBlocksWritesIntoNoBlockThatTwoTreesHold(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Zero.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nHeld.\n:::\n\nalpha beta gamma\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].SetID("p")
	tree.Children[2].SetID("p")
	before := tree.Clone()
	op := model.EditOp{Op: "replace", Find: "beta", With: ":::callout{#c1 kind=\"note\" title=\"T\"}\nWritten.\n:::\n\nend"}
	if _, err := runBatch(newBatchTree(tree), []model.EditOp{op}, nil, nil, notInTransaction); err != nil {
		t.Fatal(err)
	}
	if !tree.EqualWithBlockIDs(before) {
		t.Fatalf("the replacement changed the document it started from: its first block now reads %q", pmdoc.TextContent(tree.Children[0]))
	}
}

func TestTheIDsOfWrittenBlocksReachNoBlockThatTwoTreesHold(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("- alpha\n- beta\n")
	if err != nil {
		t.Fatal(err)
	}
	held := tree.Children[0].Children[1]
	held.Attrs = pmdoc.Attrs{Core: held.Attrs.Core}
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	r, err := valid.QuoteFinder().Find("alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := pmdoc.Parse("gamma\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := valid.Splice(r, with)
	if err != nil {
		t.Fatal(err)
	}
	stamped := withWrittenBlockIDs(tree, next)
	if stamped.Children[0].Children[1].ID() == "" {
		t.Fatal("the item without an id, in the list that the write changed, got none")
	}
	if held.ID() != "" {
		t.Fatalf("the item of the document before the write got the id %q", held.ID())
	}
}
