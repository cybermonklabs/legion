package refstest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// EmptyOldPartTables empties the tables that held the parts and the earlier words of comments and questions before
// text_editions did, so that a read after it fails where it still asks one of them. Where q is a transaction, the
// triggers that wait for its commit run first, since they fill text_editions. A truncate runs no trigger of a row, so
// text_editions keeps its rows. post_body_history keeps the rows of messages, which have no other place.
func EmptyOldPartTables(t testing.TB, q interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}) {
	t.Helper()
	for _, statement := range []string{
		`set constraints all immediate`,
		`alter table post_body_history disable trigger text_editions_follow`,
		`delete from post_body_history where comment_id is not null`,
		`alter table post_body_history enable always trigger text_editions_follow`,
		`truncate comment_blocks, comment_block_state, comment_block_texts, ask_blocks, ask_block_state, ask_block_texts`,
		`set constraints all deferred`,
	} {
		if _, err := q.Exec(t.Context(), statement); err != nil {
			t.Fatalf("empty the old tables of the parts: %s: %v", statement, err)
		}
	}
}
