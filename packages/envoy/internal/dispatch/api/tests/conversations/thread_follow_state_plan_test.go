//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const followStateBuffers = 60

func TestTheReadOfOneFollowReadsNoOtherLinkOfTheSessionUnderStaleStatistics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const session = "01a2cf5a-a764-7ef0-aacc-0e54bfc4e2ef"
	seed := func(steps ...string) {
		t.Helper()
		if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			for _, step := range append([]string{`set local session_replication_role = replica`}, steps...) {
				if _, err := tx.Exec(ctx, step); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed the links: %v", err)
		}
	}
	seed(`insert into projects (key, name, default_assignee) values ('FLW', 'FLW', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('FLW-1', 'FLW', 1, 'Followed', '{"kind":"user","id":"alice"}', 'U')`,
		`alter table graph_tuples set (autovacuum_enabled = false)`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'block', repeat('a-document-with-a-long-name-', 8) || '#b-' || gen_random_uuid(), 'in_document', 'artifact', 'OTHER-' || (n % 500), now(), '{}', n
			from generate_series(1, 20000) n`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'comment', gen_random_uuid()::text, case when n <= 50 then 'followed_by' else 'authored_by' end, 'session', md5((n % 3000)::text)::uuid::text, now(), '{}', n
			from generate_series(1, 10000) n`)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze graph_tuples, comments`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	var root string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('FLW-1', '{"kind":"user","id":"alice"}', 'A thread.') returning id::text`).Scan(&root); err != nil {
		t.Fatalf("seed the thread: %v", err)
	}
	seed(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'comment', gen_random_uuid()::text, 'followed_by', 'session', '`+session+`', now(), '{}', n from generate_series(1, 5000) n`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', '`+root+`', 'followed_by', 'session', '`+session+`', now(), '{}', 5001)`)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	sent := explaintest.RecordedTx{Tx: tx}
	state, err := conversationkit.ReadThreadFollowState(ctx, &sent, root, session)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Following() {
		t.Fatal("the read finds no follow of the session")
	}
	read := sent.Holding(t, "followed_by")
	without := read
	without.SQL = strings.Replace(read.SQL, " offset 0", "", 1)
	if without.SQL == read.SQL {
		t.Fatal("the read of the links holds no offset")
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		buffers := func(statement explaintest.Statement) (float64, string) {
			plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json"))
			top := explaintest.Nodes(t, plan)[0]
			return top.SharedHitBlocks + top.SharedReadBlocks, explaintest.Outline(t, plan)
		}
		got, plan := buffers(read)
		control, controlPlan := buffers(without)
		t.Logf("%s: the read takes %.0f buffers, and %.0f without its offset", mode, got, control)
		if got > followStateBuffers {
			t.Errorf("%s: the read takes %.0f buffers, more than %d, for one link of 5,001:\n%s", mode, got, followStateBuffers, plan)
		}
		if control <= followStateBuffers {
			t.Errorf("%s: without its offset the read takes %.0f buffers, within the bound, so the bound tells nothing:\n%s", mode, control, controlPlan)
		}
	}
}
