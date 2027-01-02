package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestZZTimeOfALiveCount(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createPrivateReferenceProject(t, tx, "PRIV")
	for _, step := range []string{
		`set local statement_timeout = 0`,
		`insert into issues (key, project_key, number, title, created_by, rank) select p || '-' || n, p, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
			from generate_series(1, 200) n cross join (values ('ACME'), ('PRIV')) k(p)`,
		`insert into asks (id, issue_key, author, question) select md5('ask' || n)::uuid, 'ACME-' || (n % 200 + 1), '{"kind":"user","id":"alice"}', 'Which ' || n || '?' from generate_series(1, 2000) n`,
		`insert into comments (id, issue_key, author, body) select md5('comment' || n)::uuid, case when n % 10 = 0 then 'PRIV-' else 'ACME-' end || (n % 200 + 1), '{"kind":"user","id":"alice"}', 'A comment ' || n from generate_series(1, 60000) n`,
		`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 1, 'paragraph', 's', 'e', 1, now() from comments`,
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			select md5('comment' || n)::uuid, 'b1', 'comment/' || md5('comment' || n)::uuid || '#b1', 'ask', md5('ask' || (case when n <= 5000 then 1 when n <= 30000 then 2 + n % 49 else 51 + n % 1950 end))::uuid::text, 'mentions' from generate_series(1, 60000) n`,
	} {
		if _, err := tx.Exec(ctx, step); err != nil {
			t.Fatalf("%.80s: %v", step, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze`); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `select md5('ask' || n)::uuid::text from generate_series(1, 50) n`)
	if err != nil {
		t.Fatal(err)
	}
	page, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	readers := []struct {
		name   string
		viewer model.Viewer
	}{
		{"server", *model.ServerViewer}, {"full member outside", accessNotPRIV}, {"full member inside", accessReadsPRIV}, {"limited member", model.Viewer{Person: "carol", Restricted: true, AnyPrivate: true, Sees: []string{"ACME"}}},
	}
	for name, ids := range map[string][]string{"one question with 5,000": page[:1], "a question with about 510": page[1:2], "a page of 49 with about 510 each": page[1:], "the page with the question of 5,000": page, "a page of 50 with about 15 each": nil} {
		if ids == nil {
			rows, _ := pool.Query(ctx, `select md5('ask' || n)::uuid::text from generate_series(101, 150) n`)
			ids, _ = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		for _, reader := range readers {
			who := model.Actor{Kind: "user", ID: "carol", Viewer: &reader.viewer}
			statement, args, err := keptAskCountStatement(ctx, who, ids)
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"auto", "force_generic_plan"} {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `set local plan_cache_mode = `+mode); err != nil {
					t.Fatal(err)
				}
				var took []time.Duration
				total := 0
				for range 12 {
					at := time.Now()
					rows, err := tx.Query(ctx, statement, args...)
					if err != nil {
						t.Fatal(err)
					}
					total = 0
					for rows.Next() {
						var id string
						var n int
						if err := rows.Scan(&id, &n); err != nil {
							t.Fatal(err)
						}
						total += n
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					took = append(took, time.Since(at))
				}
				_ = tx.Rollback(ctx)
				slices.Sort(took)
				fmt.Printf("ZZ %-38s %-20s %-18s total %6d  median %7.1f ms  max %7.1f ms\n", name, reader.name, mode, total, float64(took[6].Microseconds())/1000, float64(took[11].Microseconds())/1000)
			}
		}
	}
}
