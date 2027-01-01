package main

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writeManyIssues writes n issues, a quarter of them in the project SHUT, each with the vector of its text.
// The server writes the first two, which have a document and a comment. Each other title names the issue's
// own key, so a replica's text is not its source's.
func writeManyIssues(t *testing.T, ctx context.Context, database *store.Store, n int) error {
	t.Helper()
	writeSmallCopySource(t, database, "LCK", 2)
	if t.Failed() {
		return errors.New("the server wrote no source")
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key, name, default_assignee, next_number)
			select 'SHUT', 'Second source', default_assignee, $1::integer + 1 from projects where key = 'LCK'`, []any{n}},
		{`update projects set next_number = $1::integer + 1 where key = 'LCK'`, []any{n}},
		{`insert into issues (key, project_key, number, title, created_by, rank)
			select p.key || '-' || n, p.key, n, 'Harbour crane ' || p.key || '-' || n, i.created_by, i.rank || lpad(n::text, 6, '0') || 'i'
			from issues i cross join generate_series(3, $1::integer) n cross join lateral (select case when n % 4 = 0 then 'SHUT' else 'LCK' end) p (key)
			where i.key = 'LCK-2'`, []any{n}},
		{`update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, embedded_hash = content_hash, model = 'm', embedded_at = now()`, nil},
		{`delete from embedding_queue`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	return nil
}
