package pmdoc

import (
	"fmt"
	"testing"
)

// TestALayoutKeepsTheTransactionReadersRefusalsInBlockOrder holds the refusals a live read records
// on a layout (WithTransactionReaderRefusals): the layout's error is the first refusal in document
// order, new flags make a new layout and leave the one they were given as it was, no flags clear
// the refusal, and an agent edit's splice over a layout holding a refusal declines with
// causeRefusedContent where the same splice over the layout without one splices.
func TestALayoutKeepsTheTransactionReadersRefusalsInBlockOrder(t *testing.T) {
	t.Parallel()
	earlier := fmt.Errorf("%w: block 0 holds an embed", ErrSchema)
	later := fmt.Errorf("%w: block 4 holds binary content", ErrSchema)
	original := (&Layout{}).WithTransactionReaderRefusals([]int{0, 4}, []error{earlier, later})
	if !original.TransactionReaderRefused() {
		t.Fatal("a layout holding two refused blocks says it holds none")
	}
	if got := original.TransactionReaderError(); got != earlier {
		t.Fatalf("first refusal %v, want the earlier block's %v", got, earlier)
	}
	moved := original.WithTransactionReaderRefusals([]int{0, 4}, []error{later, earlier})
	if got := moved.TransactionReaderError(); got != later {
		t.Fatalf("after moving the blocks, first refusal %v, want %v", got, later)
	}
	cleared := original.WithTransactionReaderRefusals([]int{4}, []error{later})
	if got := cleared.TransactionReaderError(); got != later {
		t.Fatalf("after clearing the earlier block, first refusal %v, want %v", got, later)
	}
	empty := cleared.WithTransactionReaderRefusals(nil, nil)
	if empty.TransactionReaderRefused() || empty.TransactionReaderError() != nil || len(empty.readerErrors) != 0 {
		t.Fatal("the cleared layout retained a block's refusal")
	}
	if original.TransactionReaderError() != earlier {
		t.Fatal("updating the flags mutated the prior layout")
	}

	doc := document(paragraphOf(textOf("First.")), paragraphOf(textOf("Second.")), paragraphOf(textOf("Third.")))
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	next := document(doc.Children[0], paragraphOf(textOf("Second, edited.")), doc.Children[2])
	runs := []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}
	read := func(index int) (*Node, error) { return next.Children[index], nil }
	if _, _, _, ok, cause, _ := layout.AgentSplice(markdown, offsets, runs, read); !ok || cause != "" {
		t.Fatalf("the splice over a layout with no refusal declines (%v, %q); want it spliced", ok, cause)
	}
	refused := layout.WithTransactionReaderRefusals([]int{2}, []error{later})
	if _, _, _, ok, cause, _ := refused.AgentSplice(markdown, offsets, runs, read); ok || cause != causeRefusedContent {
		t.Fatalf("the splice over a layout holding a refused block answers (%v, %q); want it declined with %q", ok, cause, causeRefusedContent)
	}
	if layout.TransactionReaderRefused() {
		t.Fatal("recording a refusal changed the layout it was recorded on")
	}
}
