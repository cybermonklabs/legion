//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

//nolint:paralleltest // countRenders installs documentRenders.
func TestABlockEditOfMoreRunsThanItsDocumentTakesIsRefusedBeforeItRendersTheDocumentAgain(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	var text strings.Builder
	for part := range 800 {
		fmt.Fprintf(&text, "Part %d: %s\n\n", part, strings.Repeat("The harbour crew checks the ferry timetable. ", 9))
	}
	seedServiceText(t, service, artifactID, text.String())
	tree := liveTree(t, service, artifactID)
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	most := rewriteWork / len(markdown)
	if 2*(most+1) > len(tree.Children) {
		t.Fatalf("the document of %d bytes has %d blocks, too few for %d runs apart", len(markdown), len(tree.Children), most+1)
	}
	apart := func(runs int) []BlockEdit {
		edits := make([]BlockEdit, runs)
		for run := range runs {
			edits[run] = BlockEdit{Block: tree.Children[2*run].ID(), After: fmt.Sprintf("Part %d, checked again.", 2*run)}
		}
		return edits
	}
	rendered := countRenders(t)
	_, err = service.RewriteBlocks(context.Background(), artifactID, apart(most+1))
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Reason, fmt.Sprintf("takes at most %d runs in one edit", most)) {
		t.Errorf("an edit of %d runs on a document of %d bytes answered %v, want it refused as more runs than the document takes", most+1, len(markdown), err)
	}
	if renders := len(rendered()); renders > 1 {
		t.Errorf("the refused edit rendered the document %d times, want once to read it", renders)
	}
	if _, err := service.RewriteBlocks(context.Background(), artifactID, apart(most)); err != nil {
		t.Errorf("an edit of %d runs, the most the document takes, answered %v, want it made", most, err)
	}
}
