package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lockBodyOlder    = "97000000-0000-4000-8000-000000000002"
	lockBodyLater    = "97000000-0000-4000-8000-000000000001"
	lockBodyAsk      = "97000000-0000-4000-8000-000000000003"
	lockBodyUnused   = "97000000-0000-4000-8000-000000000004"
	lockBodyIdentity = "public.lock_body_inputs(uuid[],uuid[],uuid[],text[])"
	lockBodyCall     = "select public.lock_body_inputs($1::uuid[], $2::uuid[], $3::uuid[], $4::text[])"
)

func lockBodyClasses() RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	for _, name := range []string{"graph_nodes", "graph_tuples", "refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs"} {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func lockBodyInputs() []RowSecurityLockInput {
	return []RowSecurityLockInput{
		{
			Table: "graph_nodes",
			Rows: `select 'comment'::text as kind, input.id::text as id, null::text as project_key
from unnest(source_comments) input(id)
union all
select 'ask'::text, input.id::text, null::text from unnest(ask_ids) input(id)
union all
select 'session'::text, input.id, null::text from unnest(session_ids) input(id)`,
		},
		{
			Table: "going_request_posts",
			Rows: `select null::uuid as request_id, input.id as comment_id, null::uuid as message_id
from unnest(post_comments) input(id)`,
		},
	}
}

func TestRowSecurityLockBodyRefusesIncompleteSpecifications(t *testing.T) {
	for _, row := range []struct {
		name  string
		input RowSecurityLockInput
	}{
		{"unknown child", RowSecurityLockInput{Table: "not_a_row_security_class", Rows: "select 1 as id"}},
		{"missing child column", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 'x'::text as id, null::text as project_key"}},
		{"missing owning comment", RowSecurityLockInput{Table: "comment_block_refs", Rows: "select 'comment'::text as to_kind, 'x'::text as to_id"}},
		{"missing request identity", RowSecurityLockInput{Table: "going_request_posts", Rows: "select null::uuid as comment_id, null::uuid as message_id"}},
		{"whole row", RowSecurityLockInput{Table: "graph_nodes", Rows: "select input.* from unnest(node_ids) input(id)"}},
		{"duplicate alias", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 'comment'::text as kind, 'x'::text as id, 'y'::text as id"}},
		{"several statements", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 1 as id; select 2 as id"}},
		{"not a select", RowSecurityLockInput{Table: "graph_nodes", Rows: "delete from public.graph_nodes returning kind, id, project_key"}},
		{"data-modifying CTE", RowSecurityLockInput{Table: "graph_nodes", Rows: "with changed as (delete from public.graph_nodes returning kind, id, project_key) select kind, id, project_key from changed"}},
		{"locks in input", RowSecurityLockInput{Table: "graph_nodes", Rows: "select kind, id, project_key from public.graph_nodes for update"}},
		{"malformed SQL", RowSecurityLockInput{Table: "graph_nodes", Rows: "select ("}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{row.input}); err == nil || body != "" {
				t.Fatalf("incomplete specification returned body %q and error %v", body, err)
			}
		})
	}
	for _, field := range []string{"KeyOrder", "LockOrder"} {
		t.Run(field, func(t *testing.T) {
			classes := lockBodyClasses()
			comments := classes["comments"]
			if field == "KeyOrder" {
				comments.KeyOrder = nil
			} else {
				comments.LockOrder = 0
			}
			classes["comments"] = comments
			if _, err := RowSecurityLockBodySQL(classes, lockBodyInputs()); err == nil {
				t.Fatalf("a used source without %s was accepted", field)
			}
		})
	}
}

// TestRowSecurityLockBodyMergesHiddenSourcesBeforeTakingTheirNativeOrder: a comment's native order is its id, and the
// later comment has the lower one, so it is taken first.
func TestRowSecurityLockBodyMergesHiddenSourcesBeforeTakingTheirNativeOrder(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed_inputs_%t", reversed), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := lockBodyStore(t)
			inputs := lockBodyInputs()
			if reversed {
				slices.Reverse(inputs)
			}
			installLockBodyInputs(t, database, inputs)
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from public.comments where id = $1 for update`, lockBodyOlder); err != nil {
				t.Fatal(err)
			}
			request, requestPID := beginLockBodyRequest(t, ctx, database)
			var visible int
			if err := request.QueryRow(ctx, `select count(*) from public.comments where id = any($1::uuid[])`, []string{lockBodyOlder, lockBodyLater}).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			if visible != 0 {
				t.Fatalf("request can read %d hidden comments, so this does not test definer visibility", visible)
			}
			before := lockBodyViewer(t, ctx, request)
			answered := startRowSecurityStatement(t, ctx, request, lockBodyCall,
				[]string{lockBodyOlder, lockBodyOlder}, []string{lockBodyLater, lockBodyLater}, []string{lockBodyAsk}, []string{})
			if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); early {
				t.Fatalf("lock body did not reach the held older comment: %v", err)
			}
			requireLockBodyRowLock(t, ctx, database, `select from public.asks where id = $1 for update nowait`, true, lockBodyAsk)
			requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyLater)
			requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, false, lockBodyUnused)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the lock body after the older comment is released", answered); err != nil {
				t.Fatal(err)
			}
			requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyOlder)
			requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for no key update nowait`, false, lockBodyLater)
			if after := lockBodyViewer(t, ctx, request); after != before {
				t.Fatalf("lock body changed request role/viewer from %q to %q", before, after)
			}
			var visibleAfter int
			if err := request.QueryRow(ctx, `select count(*) from public.comments where id = any($1::uuid[])`, []string{lockBodyOlder, lockBodyLater}).Scan(&visibleAfter); err != nil {
				t.Fatal(err)
			}
			if visibleAfter != 0 {
				t.Fatalf("lock body exposed %d hidden source rows", visibleAfter)
			}
			if err := request.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, false, lockBodyLater)
		})
	}
}

func TestRowSecurityLockBodyUsesNativeNumericKeys(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	for _, sequence := range []int64{10, 2} {
		plant(t, database, "search_text_versions", map[string]any{
			"kind": "issue", "id": "LOCKCASE-1", "event_seq": sequence, "project_key": "LOCKPRIVATE", "body_from": "row",
		})
	}
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{{
		Table: "search_text_versions_spec",
		Rows:  "select 'LOCKCASE-1'::text as id, input.event_seq from unnest(numbers) input(event_seq)",
	}})
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database, "public.lock_body_numbers(numbers bigint[])", "public.lock_body_numbers(bigint[])", body)
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `select from public.search_text_versions where kind = 'issue' and id = 'LOCKCASE-1' and event_seq = 10 for update`); err != nil {
		t.Fatal(err)
	}
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	answered := startRowSecurityStatement(t, ctx, request, "select public.lock_body_numbers($1::bigint[])", []int64{10, 2})
	if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); early {
		t.Fatalf("numeric lock body did not wait for source 10: %v", err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.search_text_versions where kind = 'issue' and id = 'LOCKCASE-1' and event_seq = 2 for update nowait`, true)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "numeric lock body after source 10 is released", answered); err != nil {
		t.Fatal(err)
	}
}

func TestRowSecurityLockBodyTakesAbsentSessionsBeforeOrdinarySourcesAndLooksAgain(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	installLockBodyInputs(t, database, lockBodyInputs())
	const session = "lock body session appearing during first-use wait"
	firstUse, firstUsePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := firstUse.Exec(ctx, "select pg_advisory_xact_lock($1, hashtext($2))", SessionLockNamespace, session); err != nil {
		t.Fatal(err)
	}
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	answered := startRowSecurityStatement(t, ctx, request, lockBodyCall,
		[]string{lockBodyOlder}, []string{}, []string{}, []string{session, session})
	if err, early := awaitBlockedBy(t, database, firstUsePID, requestPID, answered); early {
		t.Fatalf("absent session did not wait for first use: %v", err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, false, lockBodyOlder)
	if _, err := firstUse.Exec(ctx, "insert into public.agent_sessions(id) values ($1)", session); err != nil {
		t.Fatal(err)
	}
	if err := firstUse.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "lock body after first use commits its new session", answered); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.agent_sessions where id = $1 for update nowait`, true, session)
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyOlder)
	var locks int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory'
		and classid::bigint = $2 and objsubid = 2 and mode = 'ShareLock' and granted`, int32(requestPID), int64(SessionLockNamespace)).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 1 {
		t.Fatalf("duplicate session inputs hold %d first-use locks, want 1", locks)
	}
}

func TestRowSecurityLockBodyHoldsBackAFirstUseAfterReturning(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	installLockBodyInputs(t, database, lockBodyInputs())
	const session = "lock body session first referenced before use"
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	if _, err := request.Exec(ctx, lockBodyCall, []string{}, []string{}, []string{}, []string{session}); err != nil {
		t.Fatal(err)
	}
	firstUse, firstUsePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	answered := startRowSecurityStatement(t, ctx, firstUse, "insert into public.agent_sessions(id) values ($1)", session)
	if err, early := awaitBlockedBy(t, database, requestPID, firstUsePID, answered); early {
		t.Fatalf("first use did not wait for the returned lock body: %v", err)
	}
	if err := request.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "first use after the referencing transaction ends", answered); err != nil {
		t.Fatal(err)
	}
}

func TestRowSecurityLockBodySkipsFirstUseLocksForExistingAndNonSessionInputs(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	installLockBodyInputs(t, database, lockBodyInputs())
	const session = "lock body existing session"
	changeRow(t, database, "insert into public.agent_sessions(id) values ($1)", session)
	for _, row := range []struct {
		name               string
		comments, sessions []string
	}{
		{"existing session", []string{}, []string{session}},
		{"non-session", []string{lockBodyOlder}, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1, hashtext($2))", SessionLockNamespace, session); err != nil {
				t.Fatal(err)
			}
			request, requestPID := beginLockBodyRequest(t, ctx, database)
			answered := startRowSecurityStatement(t, ctx, request, lockBodyCall, row.comments, []string{}, []string{}, row.sessions)
			if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); !early || err != nil {
				t.Fatalf("%s input waited for an unrelated first-use lock or failed: early=%t, error=%v", row.name, early, err)
			}
			var locks int
			if err := database.Pool.QueryRow(ctx, "select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and classid::bigint = $2", int32(requestPID), int64(SessionLockNamespace)).Scan(&locks); err != nil {
				t.Fatal(err)
			}
			if locks != 0 {
				t.Fatalf("%s input took %d absent-session locks", row.name, locks)
			}
			if err := request.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRowSecurityLockBodyEmptyInputIsCallableAndClosed(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const identity = "public.lock_body_empty()"
	installLockBodyFunction(t, database, identity, identity, body)
	var definer, pinned, publicExecute, appExecute, limitedExecute, volatile, returnsVoid bool
	if err := database.Pool.QueryRow(ctx, `select p.prosecdef,
		coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
		exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
		has_function_privilege('dispatch_app', p.oid, 'EXECUTE'),
		has_function_privilege('dispatch_row_limited', p.oid, 'EXECUTE'),
		p.provolatile = 'v', p.prorettype = 'void'::regtype
		from pg_proc p where p.oid = $1::regprocedure`, identity).Scan(&definer, &pinned, &publicExecute, &appExecute, &limitedExecute, &volatile, &returnsVoid); err != nil {
		t.Fatal(err)
	}
	if !definer || !pinned || publicExecute || !appExecute || limitedExecute || !volatile || !returnsVoid {
		t.Fatalf("wrapper contract: definer=%t pinned=%t public=%t app=%t limited=%t volatile=%t void=%t", definer, pinned, publicExecute, appExecute, limitedExecute, volatile, returnsVoid)
	}
	request, _ := beginLockBodyRequest(t, ctx, database)
	before := lockBodyViewer(t, ctx, request)
	if _, err := request.Exec(ctx, "select public.lock_body_empty()"); err != nil {
		t.Fatal(err)
	}
	if after := lockBodyViewer(t, ctx, request); after != before {
		t.Fatalf("empty lock body changed request from %q to %q", before, after)
	}
	denied, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	login := "lock_body_limited_" + randomDatabaseSuffix(t)
	for _, step := range []string{
		`create role ` + login + ` nologin`,
		`grant ` + LimitedReaderRole + ` to ` + login,
		`grant ` + login + ` to current_user with set true, inherit false`,
		`set local role ` + login,
	} {
		if _, err := denied.Exec(ctx, step); err != nil {
			t.Fatalf("run as a member of %s: %s: %v", LimitedReaderRole, step, err)
		}
	}
	if _, err := denied.Exec(ctx, "select public.lock_body_empty()"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("limited reader called the closed wrapper: %v", err)
	}
	var readerExecute bool
	if err := database.Pool.QueryRow(ctx, `select coalesce((select has_function_privilege(oid, $1::regprocedure, 'EXECUTE')
		from pg_roles where rolname = 'dispatch_reader'), false)`, identity).Scan(&readerExecute); err != nil {
		t.Fatal(err)
	}
	if readerExecute {
		t.Fatal("read-only reader can execute the lock wrapper")
	}
}

func lockBodyStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	for index, id := range []string{lockBodyOlder, lockBodyLater, lockBodyUnused} {
		plant(t, database, "comments", map[string]any{
			"id": id, "issue_key": "LOCKPRIVATE-1", "body": "hidden source", "author": map[string]any{"kind": "user", "id": "source-writer"},
			"project_key": "LOCKPRIVATE", "created_at": fmt.Sprintf("2026-01-0%dT00:00:00Z", index+1),
		})
	}
	plant(t, database, "asks", map[string]any{
		"id": lockBodyAsk, "issue_key": "LOCKPRIVATE-1", "question": "hidden source",
		"author": map[string]any{"kind": "user", "id": "source-writer"}, "project_key": "LOCKPRIVATE",
	})
	return database
}

func installLockBodyInputs(t *testing.T, database *Store, inputs []RowSecurityLockInput) {
	t.Helper()
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), inputs)
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database,
		"public.lock_body_inputs(source_comments uuid[], post_comments uuid[], ask_ids uuid[], session_ids text[])", lockBodyIdentity, body)
}

func installLockBodyFunction(t *testing.T, database *Store, signature, identity, body string) {
	t.Helper()
	changeRow(t, database, fmt.Sprintf(`create or replace function %s returns void
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $lock_body$
%s
$lock_body$;
revoke all on function %s from public;
revoke all on function %s from dispatch_row_limited;
grant execute on function %s to dispatch_app;
do $reader$ begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    revoke all on function %s from dispatch_reader;
  end if;
end $reader$;`, signature, body, identity, identity, identity, identity))
}

func beginLockBodyRequest(t *testing.T, ctx context.Context, database *Store) (pgx.Tx, uint32) {
	t.Helper()
	tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := tx.Exec(ctx, "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	if err := SetViewer(ctx, tx, Viewer{Person: "lock-reader", Sees: []string{"LOCKVISIBLE"}}); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

func lockBodyViewer(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	t.Helper()
	var viewer string
	if err := tx.QueryRow(ctx, `select concat_ws('|', current_user,
		current_setting('dispatch.viewer_sees', true), current_setting('dispatch.viewer_person', true),
		current_setting('dispatch.viewer_session', true), current_setting('dispatch.viewer_project', true),
		current_setting('dispatch.viewer_open', true))`).Scan(&viewer); err != nil {
		t.Fatal(err)
	}
	return viewer
}

func requireLockBodyRowLock(t *testing.T, ctx context.Context, database *Store, statement string, held bool, args ...any) {
	t.Helper()
	probe, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	tag, err := probe.Exec(ctx, statement, args...)
	if held {
		if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("source was not held by the lock body: %s: %v", statement, err)
		}
	} else if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("unrelated or compatible source lock did not succeed once: %s: %d rows, %v", statement, tag.RowsAffected(), err)
	}
	if err := probe.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRowSecurityLockBodyRejectsRanksSharedAcrossInputs(t *testing.T) {
	classes := lockBodyClasses()
	asks := classes["asks"]
	asks.LockOrder = classes["comments"].LockOrder
	classes["asks"] = asks
	_, err := RowSecurityLockBodySQL(classes, []RowSecurityLockInput{
		{Table: "comment_fallback_copies", Rows: "select input.id as comment_id from unnest(comment_ids) input(id)"},
		{Table: "ask_block_state", Rows: "select input.id as ask_id from unnest(ask_ids) input(id)"},
	})
	if err == nil || !strings.Contains(err.Error(), "LockOrder") {
		t.Fatalf("different inputs with a shared source rank returned %v", err)
	}
}

func TestRowSecurityLockBodyMergesSessionIDsFromEveryInput(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{
		{Table: "graph_nodes", Rows: "select 'session'::text as kind, input.id, null::text as project_key from unnest(later_sessions) input(id)"},
		{Table: "graph_nodes", Rows: "select 'session'::text as kind, input.id, null::text as project_key from unnest(earlier_sessions) input(id)"},
	})
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database, "public.lock_body_sessions(later_sessions text[], earlier_sessions text[])",
		"public.lock_body_sessions(text[],text[])", body)
	const earlier, later = "lock body a session", "lock body z session"
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1, hashtext($2))", SessionLockNamespace, later); err != nil {
		t.Fatal(err)
	}
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	answered := startRowSecurityStatement(t, ctx, request, "select public.lock_body_sessions($1::text[], $2::text[])",
		[]string{later, later}, []string{earlier, later})
	if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); early {
		t.Fatalf("combined session body did not reach the held later ID: %v", err)
	}
	var earlierHeld bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
		where pid = $1 and locktype = 'advisory' and classid::bigint = $2
		and objid::bigint = (hashtext($3)::bigint & 4294967295)
		and objsubid = 2 and mode = 'ShareLock' and granted)`,
		int32(requestPID), int64(SessionLockNamespace), earlier).Scan(&earlierHeld); err != nil {
		t.Fatal(err)
	}
	if !earlierHeld {
		t.Fatal("the later session wait began before the earlier ID from the other input was held")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the combined session body after the later ID is released", answered); err != nil {
		t.Fatal(err)
	}
}

func TestRowSecurityLockBodyUsesTheComposedSessionFallbackCondition(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	classes := lockBodyClasses()
	const fallback = "t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)"
	tuples := classes["graph_tuples"]
	if !slices.ContainsFunc(tuples.Parents, func(edge RowSecurityParent) bool {
		return edge.Table == "agent_sessions" && edge.On == fallback
	}) {
		tuples.Parents = append(tuples.Parents, rowOf("agent_sessions", fallback))
		classes["graph_tuples"] = tuples
	}
	body, err := RowSecurityLockBodySQL(classes, []RowSecurityLockInput{{
		Table: "graph_tuples",
		Rows:  "select 'session'::text as from_kind, input.id as from_id, 'touches'::text as kind, 'value'::text as to_kind, 'x'::text as to_id from unnest(session_ids) input(id)",
	}})
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database, "public.lock_body_value(session_ids text[])", "public.lock_body_value(text[])", body)
	const session = "value-only source session"
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1, hashtext($2))", SessionLockNamespace, session); err != nil {
		t.Fatal(err)
	}
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	answered := startRowSecurityStatement(t, ctx, request, "select public.lock_body_value($1::text[])", []string{session})
	if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); !early || err != nil {
		t.Fatalf("copied value input took a live fallback's absent-session lock: early=%t, error=%v", early, err)
	}
}

func TestRowSecurityLockBodyHonorsRegistryChangesBetweenGenerations(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	classes := lockBodyClasses()
	comments := classes["comments"]
	comments.FixedKeys = "fixture source protection is fixed"
	classes["comments"] = comments
	body, err := RowSecurityLockBodySQL(classes, lockBodyInputs())
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database,
		"public.lock_body_inputs(source_comments uuid[], post_comments uuid[], ask_ids uuid[], session_ids text[])", lockBodyIdentity, body)
	request, _ := beginLockBodyRequest(t, ctx, database)
	args := []any{[]string{lockBodyOlder}, []string{lockBodyOlder}, []string{}, []string{}}
	if _, err := request.Exec(ctx, lockBodyCall, args...); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, false, lockBodyOlder)
	if err := request.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	installLockBodyInputs(t, database, lockBodyInputs())
	request, _ = beginLockBodyRequest(t, ctx, database)
	if _, err := request.Exec(ctx, lockBodyCall, args...); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyOlder)
}

func TestRowSecurityLockBodyAcceptsClosedGraphWrapperInputs(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	inputs := []RowSecurityLockInput{
		{Table: "graph_nodes", Rows: `select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)`},
		{Table: "graph_tuples", Rows: `select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)`},
		{Table: "refs", Rows: `select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)`},
		{Table: "block_refs", Rows: `select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)`},
		{Table: "ask_block_refs", Rows: `select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)`},
		{Table: "comment_block_refs", Rows: `select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)`},
		{Table: "message_block_refs", Rows: `select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)`},
	}
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), inputs)
	if err != nil {
		t.Fatal(err)
	}
	const signature = `public.lock_body_graph(
  node_kinds text[], node_ids text[], node_projects text[],
  tuple_from_kinds text[], tuple_from_ids text[], tuple_kinds text[], tuple_to_kinds text[], tuple_to_ids text[],
  ref_from_kinds text[], ref_from_ids text[], ref_to_kinds text[], ref_to_ids text[],
  document_ids uuid[], document_to_kinds text[], document_to_ids text[],
  ask_ids uuid[], ask_to_kinds text[], ask_to_ids text[],
  comment_ids uuid[], comment_to_kinds text[], comment_to_ids text[],
  message_ids uuid[], message_to_kinds text[], message_to_ids text[])`
	const identity = `public.lock_body_graph(
  text[],text[],text[],text[],text[],text[],text[],text[],text[],text[],text[],text[],
  uuid[],text[],text[],uuid[],text[],text[],uuid[],text[],text[],uuid[],text[],text[])`
	installLockBodyFunction(t, database, signature, identity, body)
	request, _ := beginLockBodyRequest(t, ctx, database)
	const call = `select public.lock_body_graph(
  '{}','{}','{}','{}','{}','{}','{}','{}','{}','{}','{}','{}',
  '{}','{}','{}','{}','{}','{}',array[$1::uuid],'{}','{}','{}','{}','{}')`
	if _, err := request.Exec(ctx, call, lockBodyOlder); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyOlder)
	bad, _ := beginLockBodyRequest(t, ctx, database)
	if _, err := bad.Exec(ctx, call, "not-a-uuid"); !ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation) {
		t.Fatalf("wrong typed wrapper input returned %v, want invalid UUID", err)
	}
}

func TestRowSecurityLockBodyLocksCopiedOnlyTargets(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{{
		Table: "going_request_posts",
		Rows:  "select null::uuid as request_id, input.id as comment_id, null::uuid as message_id from unnest(post_comments) input(id)",
	}})
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database, "public.lock_body_copies(post_comments uuid[])", "public.lock_body_copies(uuid[])", body)
	request, _ := beginLockBodyRequest(t, ctx, database)
	if _, err := request.Exec(ctx, "select public.lock_body_copies($1::uuid[])", []string{lockBodyOlder, lockBodyOlder}); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, lockBodyOlder)
}

func TestRowSecurityLockBodyConsumesExpressionSessionPlans(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	classes := lockBodyClasses()
	const eventSession = "t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')"
	events := classes["events"]
	if !slices.ContainsFunc(events.Targets, func(edge RowSecurityParent) bool {
		return edge.Table == "agent_sessions" && edge.On == eventSession
	}) {
		events.Targets = append(events.Targets, rowOf("agent_sessions", eventSession))
		classes["events"] = events
	}
	for _, missing := range []bool{true, false} {
		t.Run(fmt.Sprintf("missing_payload_%t", missing), func(t *testing.T) {
			input := RowSecurityLockInput{Table: "events", Rows: `select 'user_agent_state.updated'::text as type,
  null::text as project_key, null::text as issue_key, null::uuid as artifact_id`}
			if !missing {
				input.Rows += `, jsonb_build_object('session_id', input.id) as payload from unnest(session_ids) input(id)`
			}
			body, err := RowSecurityLockBodySQL(classes, []RowSecurityLockInput{input})
			if missing {
				if err == nil || !strings.Contains(err.Error(), "payload") {
					t.Fatalf("an expression session plan without payload returned %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			installLockBodyFunction(t, database, "public.lock_body_event(session_ids text[])", "public.lock_body_event(text[])", body)
			request, requestPID := beginLockBodyRequest(t, ctx, database)
			if _, err := request.Exec(ctx, "select public.lock_body_event($1::text[])", []string{"session named in event payload"}); err != nil {
				t.Fatal(err)
			}
			var held bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and locktype = 'advisory'
				and classid::bigint = $2 and objsubid = 2 and mode = 'ShareLock' and granted)`,
				int32(requestPID), int64(SessionLockNamespace)).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if !held {
				t.Fatal("session expression in event payload took no absent-session lock")
			}
		})
	}
}

func TestRowSecurityLockBodyUsesActualGoingRequestIDs(t *testing.T) {
	ctx := testwait.Context(t)
	database := lockBodyStore(t)
	const requestID = "97000000-0000-4000-8000-000000000005"
	plant(t, database, "going_requests", map[string]any{
		"id": requestID, "project": "LOCKPRIVATE", "author": map[string]any{"kind": "user", "id": "source-writer"},
		"project_key": "LOCKPRIVATE", "owner": nil, "parties": nil,
		"target_project_keys": []string{}, "target_owner_required": false, "target_parties": []string{},
	})
	body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{
		{
			Table: "going_request_sources",
			Rows: `select input.kind, input.item_id, input.request_id
from unnest(source_kinds, source_ids, source_requests) input(kind, item_id, request_id)`,
		},
		{
			Table: "going_request_posts",
			Rows: `select input.comment_id, input.message_id, input.request_id
from unnest(post_comments, post_messages, post_requests) input(comment_id, message_id, request_id)`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	installLockBodyFunction(t, database, `public.lock_body_going(
  source_kinds text[], source_ids text[], source_requests uuid[],
  post_comments uuid[], post_messages uuid[], post_requests uuid[])`,
		"public.lock_body_going(text[],text[],uuid[],uuid[],uuid[],uuid[])", body)
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, "select from public.going_requests where id = $1 for update", requestID); err != nil {
		t.Fatal(err)
	}
	request, requestPID := beginLockBodyRequest(t, ctx, database)
	answered := startRowSecurityStatement(t, ctx, request, `select public.lock_body_going(
  $1::text[], $2::text[], $3::uuid[], $4::uuid[], $5::uuid[], $6::uuid[])`,
		[]string{"comment"}, []string{lockBodyLater}, []string{requestID},
		[]string{lockBodyOlder}, []*string{nil}, []string{requestID})
	if err, early := awaitBlockedBy(t, database, holderPID, requestPID, answered); early {
		t.Fatalf("Going lock body did not wait for the actual request source: %v", err)
	}
	for _, comment := range []string{lockBodyOlder, lockBodyLater} {
		requireLockBodyRowLock(t, ctx, database, `select from public.comments where id = $1 for update nowait`, true, comment)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "Going lock body after the actual request source is released", answered); err != nil {
		t.Fatal(err)
	}
	requireLockBodyRowLock(t, ctx, database, `select from public.going_requests where id = $1 for update nowait`, true, requestID)
	requireLockBodyRowLock(t, ctx, database, `select from public.going_requests where id = $1 for no key update nowait`, false, requestID)
}
