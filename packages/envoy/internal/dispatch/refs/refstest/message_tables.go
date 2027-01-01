package refstest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EmptyMessageTables makes the two tables that main's saved count statements join and the newest schema no longer has.
// They hold no row, so they add nothing to an answer.
func EmptyMessageTables(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table message_blocks (message_id uuid, block_id text, position integer, primary key (message_id, block_id));
		create table message_block_refs (message_id uuid, block_id text, from_node text, to_kind text, to_id text, kind text,
			primary key (to_kind, to_id, message_id, block_id, kind))`); err != nil {
		t.Fatalf("make the message tables that the saved statements join: %v", err)
	}
}
