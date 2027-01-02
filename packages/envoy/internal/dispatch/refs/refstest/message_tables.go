package refstest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EmptyMessageTables makes the three message tables that the saved statements of earlier releases read and the newest schema no
// longer has. They hold no row, so they add nothing to an answer.
func EmptyMessageTables(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table messages (id uuid primary key, issue_key text, author jsonb, body text, in_reply_to uuid, replies_to_block text,
			created_at timestamptz, edited_at timestamptz, deleted_at timestamptz);
		create table message_blocks (message_id uuid, block_id text, node_id text, excerpt text, position integer, created_at timestamptz,
			primary key (message_id, block_id));
		create table message_block_refs (message_id uuid, block_id text, from_node text, to_kind text, to_id text, kind text,
			created_at timestamptz, source_seq bigint, primary key (to_kind, to_id, message_id, block_id, kind))`); err != nil {
		t.Fatalf("make the message tables that the saved statements read: %v", err)
	}
}
