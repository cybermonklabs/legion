package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheKeyFormCheckRefusesTheCommentFormWithNoOwner: a comment with no issue and no document is
// refused where it names the comment form or no form, which is the comment form by default, and
// stored where it names the message form.
func TestTheKeyFormCheckRefusesTheCommentFormWithNoOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenLatestMigratedTestStore(t)
	for _, row := range []struct {
		name, insert string
		stored       bool
	}{
		{"the comment form", `insert into comments (author, body, direct_session_id, send_key_form) values ($1, 'A direct post.', 'sess-1', 'comment')`, false},
		{"no form", `insert into comments (author, body, direct_session_id) values ($1, 'A direct post.', 'sess-1')`, false},
		{"the message form", `insert into comments (author, body, direct_session_id, send_key_form) values ($1, 'A direct post.', 'sess-1', 'message')`, true},
		{"another form", `insert into comments (author, body, direct_session_id, send_key_form) values ($1, 'A direct post.', 'sess-1', 'steer')`, false},
	} {
		_, err := database.Pool.Exec(ctx, row.insert, `{"kind":"user","id":"alice"}`)
		var refused *pgconn.PgError
		switch {
		case row.stored && err != nil:
			t.Errorf("a direct post that names %s: %v, want it stored", row.name, err)
		case !row.stored && (!errors.As(err, &refused) || refused.ConstraintName != "comments_send_key_form_check"):
			t.Errorf("a direct post that names %s answers %v, want comments_send_key_form_check to refuse it", row.name, err)
		}
	}
}
