package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestProtectionMaintenancePreservesCommentSequenceGuards(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const comment = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'marked')`, comment)
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update comment_watermarks set project_key = null where issue_key = 'ALPHA-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comment_list_marks set project_key = null where comment_id = $1`, comment)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update comment_watermarks set project_key = 'ALPHA' where issue_key = 'ALPHA-1'`)
	changeRow(t, database, `update comment_list_marks set project_key = 'ALPHA' where comment_id = $1`, comment)
	for _, statement := range []string{
		`update comment_watermarks set seq = seq - 1 where issue_key = 'ALPHA-1'`,
		`update comment_watermarks set seq = seq where issue_key = 'ALPHA-1'`,
		`update comment_list_marks set seq = seq - 1 where comment_id = '` + comment + `'`,
		`delete from comment_watermarks where issue_key = 'ALPHA-1'`,
		`delete from comment_list_marks where comment_id = '` + comment + `'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err == nil {
			t.Errorf("sequence guard accepted %s", statement)
		}
	}
}
