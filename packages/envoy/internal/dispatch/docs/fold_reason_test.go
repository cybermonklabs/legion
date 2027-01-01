package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// If this test fails because it is brittle, delete it.
func TestAStoredLogThatDoesNotFoldIsRefusedNamingItsReasonOnce(t *testing.T) {
	t.Parallel()
	writer := newProofHistory(t, 101)
	first := writer.write("A first paragraph.\n")
	second := writer.write("A first paragraph.\n\nA second paragraph, longer than the first.\n")
	cut := second[:8]
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, first, nil); err != nil {
		t.Fatalf("apply the first row: %v", err)
	}
	refused := crdt.ApplyUpdateV1(doc, cut, nil)
	if refused == nil {
		t.Fatal("the cut second row decoded, so nothing here is tested")
	}

	_, _, misread, err := fold(context.Background(), memoryUpdates([][]byte{first, cut}), maxUpdateItems)
	if err != nil {
		t.Fatalf("fold the stored rows: %v", err)
	}
	if misread == nil {
		t.Fatal("the fold of a log whose second row does not decode reported no misread")
	}
	want := errUnfoldable.Error() + ": " + refused.Error()
	if misread.Error() != want || strings.Count(misread.Error(), crdt.ErrInvalidUpdate.Error()) != 1 || !errors.Is(misread, crdt.ErrInvalidUpdate) {
		t.Fatalf("the fold's refusal = %q, want %q, an invalid update stated once", misread, want)
	}
}

func TestAParkedUpdateThatItsSecondReadCannotDecodeIsAMisread(t *testing.T) {
	t.Parallel()
	parked, _, _ := parkedHistory(t)
	reads := 0
	_, _, misread, err := fold(context.Background(), func(ctx context.Context, use func([]byte) error) error {
		if reads++; reads == 2 {
			return memoryUpdates([][]byte{parked[0], {0xff}})(ctx, use)
		}
		return memoryUpdates(parked)(ctx, use)
	}, maxUpdateItems)
	if err != nil || !errors.Is(misread, errUnfoldable) || reads != 2 {
		t.Fatalf("the fold of parked updates that its second read cannot decode answered %v and the misread %v after %d reads, want no error and %v after 2", err, misread, reads, errUnfoldable)
	}
}
