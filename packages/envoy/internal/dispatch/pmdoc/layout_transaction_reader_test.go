package pmdoc

import (
	"fmt"
	"testing"
)

func TestLayoutKeepsTransactionReaderRefusalsInBlockOrder(t *testing.T) {
	t.Parallel()
	earlier := fmt.Errorf("%w: block 0 holds an embed", ErrSchema)
	later := fmt.Errorf("%w: block 2 holds binary content", ErrSchema)
	original := (&Layout{}).WithTransactionReaderRefusals([]int{0, 2}, []error{earlier, later})
	if !original.TransactionReaderRefused() || original.TransactionReaderError() != earlier {
		t.Fatalf("first refusal=%v; want %v", original.TransactionReaderError(), earlier)
	}
	moved := original.WithTransactionReaderRefusals([]int{0, 2}, []error{later, earlier})
	if moved.TransactionReaderError() != later || original.TransactionReaderError() != earlier {
		t.Fatal("changing block order changed the prior layout or lost the first refusal")
	}
	cleared := original.WithTransactionReaderRefusals([]int{2}, []error{later})
	empty := cleared.WithTransactionReaderRefusals(nil, nil)
	if empty.TransactionReaderRefused() || empty.TransactionReaderError() != nil || len(empty.readerErrors) != 0 {
		t.Fatal("clearing the refusal retained its error")
	}
	if original.WithTransactionReaderRefusals([]int{0, 2}, []error{earlier, later}) != original {
		t.Fatal("unchanged refusals copied the layout")
	}

	doc := &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("Second."), paragraph("Third.")}}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	next := replaceBlocks(doc, map[int]*Node{1: paragraph("Second, edited.")})
	runs := []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}
	read := func(index int) (*Node, error) { return next.Children[index], nil }
	if _, _, _, ok, cause, _ := layout.AgentSplice(markdown, offsets, runs, read); !ok || cause != "" {
		t.Fatalf("unrefused splice=%t cause=%q", ok, cause)
	}
	refused := layout.WithTransactionReaderRefusals([]int{2}, []error{later})
	if _, _, _, ok, cause, _ := refused.AgentSplice(markdown, offsets, runs, read); ok || cause != causeRefusedContent {
		t.Fatalf("refused splice=%t cause=%q; want %q", ok, cause, causeRefusedContent)
	}
	if layout.TransactionReaderRefused() {
		t.Fatal("the refusal mutated the original layout")
	}
}
