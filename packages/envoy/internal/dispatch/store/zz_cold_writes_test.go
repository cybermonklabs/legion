package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestZZColdWrites(t *testing.T) {
	database := openTestStore(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PROB', 'Probe', 'alice'), ('PROC', 'Probe', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) select 'PROB-' || n, 'PROB', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 5, '0') from generate_series(1, 400) n`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PROC-1', 'PROC', 1, 'Other', '{"kind":"user","id":"alice"}', 'z')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by) values ('PROB-1', 'PROB', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`,
		`insert into comments (id, issue_key, author, body) values ('00000000-0000-4000-8000-000000000001', 'PROB-1', '{"kind":"user","id":"alice"}', 'First')`,
		`analyze`,
	} {
		changeRow(t, database, statement)
	}
	alice := `'{"kind":"user","id":"alice"}'`
	writes := []struct{ name, sql string }{
		{"issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('PROB-900', 'PROB', 900, 'New', ` + alice + `, 'y')`},
		{"issue seq x1", `update issues set last_seq = last_seq + 1 where key = 'PROB-7'`},
		{"issue seq x40", `update issues set last_seq = last_seq + 1 where project_key = 'PROB' and number between 100 and 139`},
		{"issue status x40", `update issues set status = 'in_progress' where project_key = 'PROB' and number between 100 and 139`},
		{"issue parent", `update issues set parent_key = 'PROB-2' where key = 'PROB-3'`},
		{"event", `insert into events (issue_key, seq, type, actor, payload, notify) values ('PROB-1', 9001, 'issue.updated', ` + alice + `, '{}', false)`},
		{"comment", `insert into comments (issue_key, author, body) values ('PROB-1', ` + alice + `, 'Words')`},
		{"message", `insert into messages (issue_key, author, body) values ('PROB-1', ` + alice + `, 'Words')`},
		{"ref", `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('comment', '00000000-0000-4000-8000-000000000001', 'issue', 'PROC-1', 1)`},
		{"ref x100", `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) select 'comment', '00000000-0000-4000-8000-000000000001', 'issue', 'PROB-' || n, 1 from generate_series(1, 100) n`},
		{"node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) select 'comment', '00000000-0000-4000-8000-000000000001', 'comment', 'project', '{}', now(), ` + alice + `, null`},
		{"tuple", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who) values ('comment', '00000000-0000-4000-8000-000000000001', 'mentions', 'issue', 'PROC-1', now(), ` + alice + `)`},
		{"artifact", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('PROB-2', 'PROB', 'notes', 'notes.md', 'doc', ` + alice + `)`},
		{"head", `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ('acme/widgets', 7, repeat('a', 40), 'topic', 'open')`},
	}
	const rounds, repeats = 7, 4
	url := database.Pool.Config().ConnString()
	memory := func(conn *pgx.Conn) (bytes int64) {
		if err := conn.QueryRow(ctx, `select sum(total_bytes) from pg_backend_memory_contexts`).Scan(&bytes); err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	median := func(all []time.Duration) time.Duration { slices.Sort(all); return all[len(all)/2] }
	for _, write := range writes {
		var cold, warm []time.Duration
		var before, after int64
		failed := false
		for range rounds {
			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			before = memory(conn)
			for repeat := range repeats {
				tx, err := conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				if _, err = tx.Exec(ctx, write.sql); err == nil {
					_, err = tx.Exec(ctx, `set constraints all immediate`)
				}
				took := time.Since(began)
				_ = tx.Rollback(ctx)
				if err != nil {
					t.Logf("COLD %s failed: %v", write.name, err)
					failed = true
					break
				}
				if repeat == 0 {
					cold = append(cold, took)
				} else {
					warm = append(warm, took)
				}
			}
			after = memory(conn)
			_ = conn.Close(ctx)
			if failed {
				break
			}
		}
		if !failed {
			t.Logf("COLD %-18s first %8.1f ms  later %7.1f ms  memory %5.1f -> %5.1f MB", write.name,
				float64(median(cold).Microseconds())/1000, float64(median(warm).Microseconds())/1000, float64(before)/1e6, float64(after)/1e6)
		}
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, write := range writes {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tx.Exec(ctx, write.sql)
		_ = tx.Rollback(ctx)
	}
	t.Logf("COLD one connection after every write: %.1f MB", float64(memory(conn))/1e6)
}
