package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorRepairLeavesNoCopyOfAnOwnerHiddenMeanwhile(t *testing.T) {
	t.Parallel()
	const (
		document = "51515151-5151-4515-8515-515151515151"
		comment  = "52525252-5252-4525-8525-525252525252"
		message  = "53535353-5353-4535-8535-535353535353"
		ask      = "54545454-5454-4545-8545-545454545454"
	)
	for _, row := range []struct {
		name, kind, owner, window, hide string
	}{
		{"comment soft delete", "comment_block", "comment/" + comment, "comment/" + comment + "#b1", `update comments set deleted_at = now() where id = '` + comment + `'`},
		{"comment hard delete", "comment_block", "comment/" + comment, "comment/" + comment + "#b1", `delete from comments where id = '` + comment + `'`},
		{"message soft delete", "message_block", "message/" + message, "message/" + message + "#b1", `update messages set deleted_at = now() where id = '` + message + `'`},
		{"message hard delete", "message_block", "message/" + message, "message/" + message + "#b1", `delete from messages where id = '` + message + `'`},
		{"ask hard delete", "ask_part", "ask/" + ask, "ask/" + ask + "#q", `delete from asks where id = '` + ask + `'`},
		{"document hard delete", "document_block", document, document + "#b1", `delete from artifacts where id = '` + document + `'`},
		{"document deleted mark", "document_block", document, document + "#b1", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + document + `', now(), '{"kind":"user","id":"alice"}')`},
		{"issue hard delete", "issue", "LABL-9", "LABL-9", `delete from issues where key = 'LABL-9'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "seed the owners", `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ('`+document+`', 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}');
				insert into comments (id, issue_key, author, body) values ('`+comment+`', 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment');
				insert into messages (id, issue_key, author, body) values ('`+message+`', 'LABL-1', '{"kind":"user","id":"alice"}', 'Message');
				insert into asks (id, issue_key, author, question) values ('`+ask+`', 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?');
				insert into issues (key, project_key, number, title, created_by, rank) values ('LABL-9', 'LABL', 9, 'Issue', '{"kind":"user","id":"alice"}', '00000009')`)
			execFixture(t, ctx, db, "clear the selected sources", `delete from embeddings where kind = $1`, row.kind)
			execFixture(t, ctx, db, "embed its source", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ($1, $2, 'text', 'h', 'h', array_fill(0.01::real, array[1536])::vector, 'first', now())`, row.kind, row.window)
			execFixture(t, ctx, db, "clear earlier repairs", `delete from meaning_vectors_owner_repairs`)
			execFixture(t, ctx, db, "queue before the barrier transaction", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ($1, $2, clock_timestamp() - interval '1 minute')`, row.kind, row.owner)
			var definition string
			if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_repair_owner(text,text)'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			const marker = "  delete from public.meaning_vectors v\n"
			if strings.Count(definition, marker) != 1 {
				t.Fatal("the repair's copy barrier marker is missing or repeated")
			}
			execFixture(t, ctx, db, "hold the repair after its owner read", strings.Replace(definition, marker,
				"  perform set_config('lock_timeout', '0', true);\n  perform pg_advisory_xact_lock(hashtext(current_database()), 9101);\n"+marker, 1))
			barrier, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = barrier.Rollback(context.Background()) }()
			readerSQL(t, barrier, `select pg_advisory_xact_lock(hashtext(current_database()), 9101)`)
			repaired := make(chan error, 1)
			go func() {
				_, _, err := repairOneMeaningVectorOwner(ctx, db.Pool, nil)
				repaired <- err
			}()
			repairPID := testwait.UntilBeforeAnswer(t, "it read its owner and stood at the barrier", "the repair", repaired, func() (int32, bool) {
				var pid int32
				if err := db.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity where datname = current_database()
					and $1 = any(pg_blocking_pids(pid)) limit 1), 0)`, int(barrier.Conn().PgConn().PID())).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				return pid, pid != 0
			})
			hide, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hide.Rollback(context.Background()) }()
			readerSQL(t, hide, `set local lock_timeout = '0'`)
			readerSQL(t, hide, row.hide)
			hidePID := int(hide.Conn().PgConn().PID())
			hidden := make(chan error, 1)
			go func() { hidden <- hide.Commit(ctx) }()
			waited := testwait.Until(t, "the hide to commit or wait for the repair", func() (bool, bool) {
				if len(hidden) != 0 {
					return false, true
				}
				var waits bool
				if err := db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, repairPID, hidePID).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			if err := barrier.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the repair after its barrier", repaired); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the hiding commit", hidden); err != nil {
				t.Fatal(err)
			}
			if copies := repairCount(t, db, `select count(*) from meaning_vectors where kind = $1 and id = $2`, row.kind, row.window); copies != 0 {
				t.Errorf("the repair left %d copies after the hide committed (hide waited for repair: %t)", copies, waited)
			}
		})
	}
}
