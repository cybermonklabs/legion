//go:build testhooks

package store

import "testing"

// TestAFinishedKeyFillPassesOverADroppedMessageTable starts the fill again after a later release dropped the message tables.
func TestAFinishedKeyFillPassesOverADroppedMessageTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("KeyFillsDone answers %t (%v) before the drop, want true", done, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `drop table message_deliveries, message_blocks, message_block_state, message_block_refs, messages cascade`); err != nil {
		t.Fatal(err)
	}
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Errorf("the finished fill answers %v without the message tables, want nil", err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("KeyFillsDone answers %t (%v) after the drop, want true", done, err)
	}
}
