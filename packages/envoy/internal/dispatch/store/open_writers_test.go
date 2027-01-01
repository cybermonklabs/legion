package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheOpenWritersIncludeACallThatStillRunsAnEarlierFunctionBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, windowPreparationVersion))
	seedSwitchProject(t, database)
	switchExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SWIT', 'membership', 'Membership', 'doc', '{"kind":"user","id":"alice"}')`, switchWindowOwner)
	enqueueSwitchWindows(t, database.Pool, switchWindow{Suffix: "first", Text: "Same text.", Covers: []string{"first", "old"}})
	holder := beginSwitchTx(t, database)
	switchExec(t, holder, `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot('document_block', $1)])`, switchWindowOwner)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	old, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	pid := int32(conn.PgConn().PID())
	called := make(chan error, 1)
	go func() {
		_, err := old.Exec(ctx, `select public.embedding_windows_enqueue('document_block', $1,
			'[{"suffix":"first","text":"Same text.","covers":["first","incoming"]}]'::jsonb)`, switchWindowOwner)
		called <- err
	}()
	waitForPIDQueuedBehind(t, holder, pid)
	if err := database.MigrateThrough(ctx, 20261230225200); err != nil {
		t.Fatal(err)
	}
	requireEnded := func(when string, writers []string, want bool) {
		t.Helper()
		if ended, err := WritersEnded(ctx, database.Pool, writers); err != nil || ended != want {
			t.Fatalf("%s: the open transactions ended %t, %v; want %t", when, ended, err, want)
		}
	}
	open := func() []string {
		t.Helper()
		writers, err := OpenWriters(ctx, database.Pool, "")
		if err != nil {
			t.Fatal(err)
		}
		return writers
	}
	requireEnded("while the earlier function waits in its body", open(), false)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the earlier function body to return", called); err != nil {
		t.Fatal(err)
	}
	writers := open()
	requireEnded("before the earlier writer commits", writers, false)
	hidden, err := OpenWriters(ctx, database.Pool, fmt.Sprintf(`(select * from pg_catalog.pg_stat_activity where pid <> %d)`, pid))
	if err != nil {
		t.Fatal(err)
	}
	requireEnded("with the earlier writer's session hidden", hidden, false)
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireSwitchText(t, database.Pool, "the old body's inherited stale covers", "first,old",
		`select array_to_string(covers, ',') from embeddings where kind = 'document_block' and id = $1 || '#first'`, switchWindowOwner)
	requireEnded("after the earlier writer committed", writers, true)
}
