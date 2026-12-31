package docs

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type batchGen struct {
	*rand.Rand
	typed, marked int
}

func (g *batchGen) one(from ...string) string { return from[g.IntN(len(from))] }

func (g *batchGen) words() string {
	words := make([]string, 1+g.IntN(3))
	for index := range words {
		words[index] = g.one("alpha", "beta", "gamma", "delta", "one", "two", "é", "😀", "a1", "end.")
	}
	return strings.Join(words, " ")
}

func (g *batchGen) inline() string {
	runs := make([]string, 1+g.IntN(4))
	for index := range runs {
		words := g.words()
		runs[index] = g.one(words, words, words, words, "**"+words+"**", "*"+words+"*", "`"+words+"`",
			"["+words+"](https://example.com/a)", "https://example.com/b", "~~"+words+"~~")
	}
	return strings.Join(runs, " ")
}

func (g *batchGen) block() string {
	switch g.IntN(12) {
	case 0, 1:
		return strings.Repeat("#", 1+g.IntN(3)) + " " + g.words()
	case 2:
		return "- " + g.inline() + "\n- " + g.inline() + "\n  - " + g.inline()
	case 3:
		return "- [ ] " + g.inline() + "\n- [x] " + g.inline()
	case 4:
		return "1. " + g.inline() + "\n2. " + g.inline() + "\n\n   " + g.inline()
	case 5:
		return "| " + g.words() + " | " + g.words() + " |\n| --- | --- |\n| " + g.inline() + " | " + g.words() + " |\n| " + g.words() + " | " + g.inline() + " |"
	case 6:
		return "> " + g.inline() + "\n>\n> " + g.inline()
	case 7:
		g.typed++
		return fmt.Sprintf(":::callout{#c%d kind=\"note\" title=\"T\"}\n%s\n\n%s\n:::", g.typed, g.inline(), g.inline())
	case 8:
		g.typed++
		return fmt.Sprintf(":::ask{#q%d urgency=\"med\" multiple=\"false\"}\n%s?\n\n- %s: %s\n- %s: %s\n:::", g.typed, g.words(), g.words(), g.words(), g.words(), g.words())
	case 9:
		return "```\n" + g.words() + "\n" + g.words() + "\n```"
	}
	return g.inline()
}

func (g *batchGen) document() *pmdoc.Node {
	blocks := make([]string, 4+g.IntN(8))
	for index := range blocks {
		blocks[index] = g.block()
	}
	tree, err := pmdoc.Parse(strings.Join(blocks, "\n\n") + "\n")
	if err != nil {
		return g.document()
	}
	var texts []*pmdoc.Node
	named := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" {
			texts = append(texts, node)
		}
		if mintedBlockID.MatchString(node.ID()) {
			named++
			if node.SetID(fmt.Sprintf("b%d", named)); g.IntN(40) == 0 {
				node.SetID("b1")
			}
		}
		return true
	})
	for range g.IntN(4) {
		first := g.IntN(len(texts))
		if g.IntN(3) > 0 {
			g.marked++
		}
		for _, node := range texts[first:min(len(texts), first+1+g.IntN(2))] {
			mark := pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(fmt.Sprintf("m%d", g.marked)), By: pmdoc.Some("user:alice")}}}
			if !slices.ContainsFunc(node.Marks, func(held pmdoc.Mark) bool { return held.Type == mark.Type }) {
				node.Marks = append(slices.Clone(node.Marks), mark)
			}
		}
	}
	return tree
}

func (g *batchGen) quoteOf(tree *pmdoc.Node) string {
	var texts []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if text := pmdoc.TextContent(node); text != "" && len(node.Children) > 0 && node.Children[0].Type == "text" {
			texts = append(texts, text)
		}
		return true
	})
	if len(texts) == 0 || g.IntN(20) == 0 {
		return g.words()
	}
	chars := []rune(texts[g.IntN(len(texts))])
	if g.IntN(3) == 0 {
		return string(chars)
	}
	from := g.IntN(len(chars))
	quote := string(chars[from : from+1+g.IntN(len(chars)-from)])
	return g.one(quote, quote, quote, quote, quote, quote+" ", "**"+quote+"**", "# "+quote, "- "+strings.TrimSpace(quote), "["+quote+"](https://example.com/a)")
}

func (g *batchGen) idOf(tree *pmdoc.Node, nodeType string) string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" && (nodeType == "" || node.Type == nodeType) {
			ids = append(ids, node.ID())
		}
		return true
	})
	if len(ids) == 0 {
		return "absent"
	}
	return ids[g.IntN(len(ids))]
}

func (g *batchGen) with() string {
	switch g.IntN(16) {
	case 0:
		return ""
	case 1:
		return g.inline() + "\n\n" + g.block()
	case 2:
		return "- " + g.inline()
	case 3:
		return "[x] " + g.words()
	case 4:
		return strings.Repeat("#", 1+g.IntN(3)) + " " + g.words()
	case 5:
		return g.words() + "[^1]"
	case 6:
		return g.words() + "\\\n" + g.words()
	case 7:
		return " " + g.words() + " "
	case 8, 9, 10:
		return g.inline()
	}
	return g.words()
}

func (g *batchGen) anchor(tree *pmdoc.Node, op *model.EditOp) {
	anchor := g.one("start", "end", "block:"+g.idOf(tree, ""), "block:"+g.idOf(tree, "list_item"), "heading:"+g.quoteOf(tree), g.quoteOf(tree), g.quoteOf(tree))
	if g.IntN(2) == 0 {
		op.After = anchor
	} else {
		op.Before = anchor
	}
}

func (g *batchGen) operation(tree *pmdoc.Node) model.EditOp {
	var op model.EditOp
	if g.IntN(3) == 0 {
		op.Occurrence = new(g.IntN(3))
	}
	switch g.IntN(16) {
	case 0:
		op.Op, op.Markdown = "insert", g.block()
		g.anchor(tree, &op)
	case 1:
		op.Op, op.Markdown = "insert", g.one("| x | y |", "- "+g.inline(), "[^1]: "+g.words(), g.block())
		if op.Into = "block:" + g.idOf(tree, "callout"); g.IntN(2) == 0 {
			op.Into = ""
			g.anchor(tree, &op)
		}
	case 2:
		op.Op, op.Find = "delete", g.quoteOf(tree)
	case 3:
		op.Op, op.Block = "delete", g.idOf(tree, g.one("", "", "paragraph", "list_item"))
	case 4:
		op.Op, op.Block = "move", g.idOf(tree, g.one("", "paragraph", "list_item"))
		g.anchor(tree, &op)
	case 5:
		op.Op, op.Block, op.Type, op.Attributes = "retype", g.idOf(tree, g.one("", "paragraph")), "callout", model.EditAttributes{"kind": json.RawMessage(`"note"`)}
	case 6:
		op.Op, op.Block, op.Index = g.one("delete_row", "delete_column"), g.idOf(tree, "table"), json.RawMessage(strconv.Itoa(g.IntN(4)))
	default:
		op.Op, op.Find, op.With = "replace", g.quoteOf(tree), g.with()
	}
	return op
}

var mintedBlockID = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func describedBatch(batch editBatch, err error) string {
	fresh := map[string]string{}
	named := func(text string) string {
		return mintedBlockID.ReplaceAllStringFunc(text, func(id string) string {
			if fresh[id] == "" {
				fresh[id] = fmt.Sprintf("fresh%d", len(fresh)+1)
			}
			return fresh[id]
		})
	}
	if err != nil {
		types := []string{}
		for reason := err; reason != nil; reason = errors.Unwrap(reason) {
			types = append(types, fmt.Sprintf("%T", reason))
		}
		return named(fmt.Sprintf("refused with %s: %v", strings.Join(types, " "), err))
	}
	var out strings.Builder
	var describe func(node *pmdoc.Node)
	describe = func(node *pmdoc.Node) {
		fmt.Fprintf(&out, "(%s#%s %q", node.Type, node.ID(), node.Text)
		for _, mark := range node.Marks {
			fmt.Fprintf(&out, " @%s %s", mark.Type, mark.Attrs.ID().Value())
		}
		for _, child := range node.Children {
			describe(child)
		}
		out.WriteByte(')')
	}
	describe(batch.tree)
	markdown, renderErr := pmdoc.Render(batch.tree)
	fmt.Fprintf(&out, "\n%s\n%v\nunchanged %v of %d, linked %t, staged links %d\n", markdown, renderErr, batch.unchanged, batch.operations, batch.linked, batch.stagedLinks)
	for _, write := range batch.written {
		fmt.Fprintf(&out, "wrote %v\n", write.ids)
	}
	fmt.Fprintf(&out, "removed %+v\nmoved %v\n", batch.removedMarks, batch.moveBlocks)
	return named(out.String())
}

func unlessItPanics(run func() (editBatch, error)) (batch editBatch, err error) {
	defer func() {
		if recover() != nil {
			batch, err = editBatch{}, errPanicked
		}
	}()
	return run()
}

var errPanicked = errors.New("the batch panicked")

const generatedBatches = 1500

func TestABatchAnswersAsWhereEachOperationReadsADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	const shards = 8
	for shard := range uint64(shards) {
		t.Run(strconv.FormatUint(shard, 10), func(t *testing.T) {
			t.Parallel()
			done := map[string]int{}
			refused := 0
			for seed := shard; seed < generatedBatches; seed += shards {
				ops, answered := requireBatchLikeFrozen(t, seed)
				if !answered {
					refused++
					continue
				}
				for _, op := range ops {
					done[op.Op]++
				}
			}
			for _, name := range []string{"replace", "insert", "delete", "move", "retype", "delete_row"} {
				if done[name] < 2 {
					t.Errorf("a batch that was not refused did %s %d times, too few to compare", name, done[name])
				}
			}
			if refused < 20 {
				t.Errorf("%d batches were refused, too few to compare", refused)
			}
		})
	}
}

func requireBatchLikeFrozen(t *testing.T, seed uint64) (ops []model.EditOp, answered bool) {
	t.Helper()
	g := &batchGen{Rand: rand.New(rand.NewPCG(20261231, seed))}
	tree := g.document()
	started, frozenTree := tree.Clone(), tree.Clone()
	latest := tree
	for range 1 + g.IntN(8) {
		op := g.operation(latest)
		batch, err := unlessItPanics(func() (editBatch, error) {
			return frozenRunBatch(newBatchTree(frozenTree.Clone()), append(slices.Clone(ops), op), nil)
		})
		if err != nil && g.IntN(12) > 0 {
			continue
		}
		if ops = append(ops, op); err != nil {
			break
		}
		latest = batch.tree
	}
	start := newBatchTree(tree)
	if g.IntN(2) == 0 {
		valid, err := pmdoc.ValidateDocument(tree, "test")
		if err != nil {
			t.Fatalf("seed %d: the generated document is not valid: %v", seed, err)
		}
		start = validatedBatchTree(valid)
	}
	compare := func(when string, batch, frozen editBatch, err, frozenErr error) {
		t.Helper()
		if got, want := describedBatch(batch, err), describedBatch(frozen, frozenErr); got != want {
			t.Fatalf("seed %d: %s of %s answers\n%s\nwant\n%s", seed, when, describedOperations(ops), got, want)
		}
		if err == nil && !batch.tree.Equal(frozen.tree) {
			t.Fatalf("seed %d: %s of %s answers a tree whose attributes differ", seed, when, describedOperations(ops))
		}
		if !tree.EqualWithBlockIDs(started) {
			t.Fatalf("seed %d: %s of %s changed the document it started from", seed, when, describedOperations(ops))
		}
	}
	batch, err := unlessItPanics(func() (editBatch, error) {
		return runBatch(newBatchTree(tree), ops, nil, "", nil, notInTransaction)
	})
	frozen, frozenErr := unlessItPanics(func() (editBatch, error) {
		return frozenRunBatch(newBatchTree(frozenTree.Clone()), ops, nil)
	})
	compare("a batch that reads nothing back", batch, frozen, err, frozenErr)
	batch, err = unlessItPanics(func() (editBatch, error) {
		return runBatch(start, ops, nil, "", blockReadBacks{}, notInTransaction)
	})
	frozen, frozenErr = unlessItPanics(func() (editBatch, error) {
		return frozenRunBatch(newBatchTree(frozenTree), ops, blockReadBacks{})
	})
	compare("a batch", batch, frozen, err, frozenErr)
	if err != nil {
		return ops, false
	}
	batch, err = settleBatchTree(batch)
	frozen, frozenErr = settleBatchTree(frozen)
	compare("the settled batch", batch, frozen, err, frozenErr)
	return ops, err == nil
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
	if _, err := runBatch(newBatchTree(tree), []model.EditOp{op}, nil, "", nil, notInTransaction); err != nil {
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
	r, err := valid.QuoteFinder().Find("alpha", nil, nil)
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

func describedOperations(ops []model.EditOp) string {
	described, err := json.Marshal(ops)
	if err != nil {
		return err.Error()
	}
	return string(described)
}

func frozenRunBatch(start *batchTree, ops []model.EditOp, backs blockReadBacks) (editBatch, error) {
	var labels []string
	var replacements map[int][]string
	for index, op := range ops {
		labels = appendFootnoteLabels(labels, pmdoc.DefinedFootnoteLabels(op.Markdown))
		with := pmdoc.DefinedFootnoteLabels(op.With)
		if len(with) == 0 {
			continue
		}
		switch {
		case op.Op != "replace":
			labels = appendFootnoteLabels(labels, with)
		case index == 0:
			if !replacementTargetsCode(start, withLineFeeds(op)) {
				labels = appendFootnoteLabels(labels, with)
			}
		default:
			if replacements == nil {
				replacements = make(map[int][]string)
			}
			replacements[index] = with
		}
	}
	if len(replacements) != 0 {
		predicted := slices.Clone(labels)
		for index := range ops {
			predicted = appendFootnoteLabels(predicted, replacements[index])
		}
		_, _ = frozenRunBatchWithFootnotes(newBatchTree(start.node), ops, nil, nil, predicted, replacements)
		for index := range ops {
			labels = appendFootnoteLabels(labels, replacements[index])
		}
	}
	if mayDefineFootnotesBesideLinks(ops) {
		if first, err := frozenRunBatchWithFootnotes(newBatchTree(start.node), ops, nil, nil, labels, nil); err == nil && first.linked {
			labels = appendFootnoteLabels(labels, pmdoc.FootnoteDefinitionLabels(first.tree))
		}
	}
	var kept *pmdoc.WrittenReadBack
	if backs != nil {
		kept = &pmdoc.WrittenReadBack{}
	}
	return frozenRunBatchWithFootnotes(start, ops, backs, kept, labels, nil)
}

func frozenRunBatchWithFootnotes(start *batchTree, ops []model.EditOp, backs blockReadBacks, kept *pmdoc.WrittenReadBack, labels []string, replacements map[int][]string) (editBatch, error) {
	tree := start
	tree.footnotes = labels
	beforeTree := start.node
	budget := pmdoc.NewWriteBudget()
	valid, err := tree.validated("EncodeTokenJSON")
	if err != nil {
		return editBatch{}, err
	}
	before, err := validToken(valid)
	if err != nil {
		return editBatch{}, err
	}
	removed := make(map[string]batchRemoval)
	var unchanged []int
	written := make([]operationWrite, len(ops))
	tellOperationsApart := len(ops) > 1
	var blockText map[string]string
	if tellOperationsApart {
		blockText = pmdoc.BlockText(tree.node)
	}
	markedBefore := anchoredMarkSplits(tree.node)
	var removedMarks map[pmdoc.MarkRef]markRecord
	deferredAt, deferredField := -1, ""
	for index, op := range ops {
		op = withLineFeeds(op)
		if removal, alreadyRemoved := removed[op.Block]; op.Block != "" && alreadyRemoved {
			return editBatch{}, stampOperation(index, removedBlockError(op.Block, removal))
		}
		if _, candidate := replacements[index]; candidate && replacementTargetsCode(tree, op) {
			delete(replacements, index)
		}
		var deleted deleteTarget
		var next *pmdoc.Node
		var err error
		if op.Op == "delete" {
			deleted, next, err = deleteOperation(tree, op)
		} else {
			next, err = applyOperation(tree, op, budget, backs, kept)
		}
		if err != nil {
			return editBatch{}, stampOperation(index, err)
		}
		if replacements != nil && budget.ReadLinkDefinition() {
			return editBatch{}, nil
		}
		if field := tree.deferredReadBack; field != "" {
			tree.deferredReadBack = ""
			if deferredAt < 0 {
				deferredAt, deferredField = index, field
			}
		}
		if next.Equal(tree.node) {
			unchanged = append(unchanged, index)
		}
		var wrote []string
		if tellOperationsApart {
			prior := blockText
			written[index].ids, blockText = pmdoc.BlocksGainingText(blockText, next)
			switch {
			case index+1 == len(ops):
			case op.Op == "insert":
				for id := range blockText {
					if _, held := prior[id]; !held {
						wrote = append(wrote, id)
					}
				}
			case op.Op == "move":
				valid, err := tree.validated("BlockDescendantIDs")
				if err == nil {
					wrote, err = valid.BlockDescendantIDs(op.Block)
				}
				if err != nil {
					return editBatch{}, stampOperation(index, err)
				}
			}
		}
		if len(markedBefore) > 0 {
			markedAfter := anchoredMarkSplits(next)
			if removedMarks, err = recordRemovedMarkBlocks(removedMarks, tree.node, markedBefore, markedAfter); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
			markedBefore = markedAfter
		}
		if op.Op == "delete" && op.Block != "" {
			for blockID := range deleted.held {
				removed[blockID] = batchRemoval{
					operation: index,
					parent:    op.Block,
					cascaded:  blockID != op.Block,
				}
			}
		}
		tree = tree.next(next.Clone(), wrote)
		tree.prior = pmdoc.ValidDocument{}
	}
	if deferredAt >= 0 {
		if err := pmdoc.RefuseMisreadWrite(beforeTree, tree.node, kept); err != nil {
			return editBatch{}, stampOperation(deferredAt, invalidSchemaOp(deferredField, err))
		}
	}
	moveBlocks := map[string]bool{}
	for _, op := range ops {
		if op.Op == "move" && op.Block != "" {
			moveBlocks[op.Block] = true
		}
	}
	return editBatch{
		tree:         tree.node,
		beforeTree:   beforeTree,
		before:       before,
		unchanged:    unchanged,
		operations:   len(ops),
		written:      written,
		removedMarks: removedMarks,
		moveBlocks:   moveBlocks,
		backs:        backs,
		linked:       budget.ReadLinkDefinition(),
		kept:         kept,
		stagedLinks:  budget.DroppedImageLinks(),
	}, nil
}
