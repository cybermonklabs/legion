package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGraphSourceLocksWaitForHiddenRowsWithoutChangingTheCaller(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, request := openRequestProbe(t)
	comments := seedGraphLockComments(t, database)
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate", true: "queued"}[queued], func(t *testing.T) {
			callCtx := WithOwnerRules(WithViewer(ctx, Viewer{
				Person: "alice", Session: "source-lock-session", Sees: []string{"PUB"}, HeldTo: "PUB",
			}), "POST /source-lock", []OwnerRule{OwnerStatesDerivedGraph})
			tx, err := request.Begin(callCtx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			before := graphLockCaller(t, callCtx, tx)
			var hidden int
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("hidden source is readable before locking: count=%d error=%v", hidden, err)
			}
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, comments[0]); err != nil {
				t.Fatal(err)
			}
			inputs := GraphSourceLockInputs{
				RefFromKinds: []string{"comment"}, RefFromIDs: []string{comments[0]},
				RefToKinds: []string{""}, RefToIDs: []string{""},
			}
			writer := sessionWriter{name: "hidden graph source lock", tx: tx, pid: tx.Conn().PgConn().PID(), write: func(ctx context.Context, tx pgx.Tx) error {
				if queued {
					return RunWrite(ctx, tx, func(b *WriteBatch) error {
						QueueGraphSourceLocks(b, OwnerStatesDerivedGraph, inputs)
						b.Queue("write public content after the source lock", `insert into rls_probe values (90, 'PUB')`)
						return nil
					})
				}
				return LockGraphSources(ctx, tx, OwnerStatesDerivedGraph, inputs)
			}}
			finish := writer.writeBehind(t, callCtx, database, sessionWriter{name: "hidden comment holder", tx: holder, pid: holderPID})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish()
			if after := graphLockCaller(t, callCtx, tx); !reflect.DeepEqual(after, before) || after[0] != RequestRole {
				t.Fatalf("source locking changed caller role/settings: before=%q after=%q", before, after)
			}
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("source locking exposed hidden content: count=%d error=%v", hidden, err)
			}
			want := []int{1}
			if queued {
				want = []int{1, 90}
			}
			if got := readProbe(t, callCtx, tx); !slices.Equal(got, want) {
				t.Fatalf("ordinary SQL after locking read %v, want %v", got, want)
			}
			if _, err := tx.Exec(callCtx, `insert into rls_probe values (91, 'PRIV')`); !refusedByPolicy(err) {
				t.Fatalf("source locking permitted a hidden content write: %v", err)
			}
		})
	}
}

func TestGraphSourceLocksRequireDeclaredAuthorityBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "POST /undeclared-source-lock", nil)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := LockGraphSources(ctx, tx, OwnerStatesDerivedGraph, GraphSourceLockInputs{}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared immediate lock answered %v", err)
	}
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		b.Queue("ordinary write before an undeclared source lock", `insert into rls_probe values (92, 'PUB')`)
		QueueGraphSourceLocks(b, OwnerStatesDerivedGraph, GraphSourceLockInputs{})
		return nil
	}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared queued lock answered %v", err)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatalf("undeclared source-lock batch sent partial writes: %v", got)
	}
	if got := graphLockCaller(t, ctx, tx); got[0] != RequestRole {
		t.Fatalf("refusal changed request role: %q", got)
	}
}

// The propagation of a document's keys takes several rows of a table in that table's KeyOrder. This function takes them in
// the same order, or the two writes could wait for each other.
func TestGraphSourceLocksTakeTheRowsOfATableInTheOrderOfAPropagation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	const (
		document         = "98000000-0000-4000-8000-000000000001"
		earlier, lowerID = "ffffffff-ffff-4fff-8fff-fffffffffff0", "00000000-0000-4000-8000-000000000001"
	)
	for index, project := range []string{"LOCKSRC", "LOCKDST"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project, "number": index + 1})
	}
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'LOCKSRC', 'locks', 'Locks', 'doc', '{"kind":"user","id":"alice"}')`, document)
	for day, id := range []string{earlier, lowerID} {
		for _, statement := range []string{
			`insert into comments (id, artifact_id, author, body, created_at) values ($1, $2, '{"kind":"user","id":"alice"}', 'a source', '2020-01-01'::timestamptz + make_interval(days => $3))`,
			`insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, event_seq, created_at)
				values ($1, 'LOCKSRC-1', 'LOCKSRC-1', $2, 'c-one', 1, 'sha', '', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}', 1, '2020-01-01'::timestamptz + make_interval(days => $3))`,
		} {
			changeRow(t, database, statement, id, document, day)
		}
		changeRow(t, database, `insert into messages (id, issue_key, author, body, created_at)
			values ($1, 'LOCKSRC-1', '{"kind":"user","id":"alice"}', 'a source', '2020-01-01'::timestamptz + make_interval(days => $2))`, id, day)
	}
	both, none := []uuid.UUID{uuid.MustParse(earlier), uuid.MustParse(lowerID)}, []string{"", ""}
	lock := func(inputs GraphSourceLockInputs) sessionWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			return LockGraphSources(ctx, tx, OwnerWritesTextReferences, inputs)
		}
	}
	move := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update artifacts set project_key = 'LOCKDST' where id = $1`, document)
		return err
	}
	comments := lock(GraphSourceLockInputs{CommentIDs: both, CommentToKinds: none, CommentToIDs: none})
	results := lock(GraphSourceLockInputs{RefFromKinds: []string{"issue", "issue"}, RefFromIDs: []string{"LOCKSRC-1", "LOCKSRC-1"},
		RefToKinds: []string{"result", "result"}, RefToIDs: []string{lowerID, earlier}})
	messages := lock(GraphSourceLockInputs{MessageIDs: both, MessageToKinds: none, MessageToIDs: none})
	// takesOther says whether write, while it waits for the row first of table, holds the other one already.
	takesOther := func(t *testing.T, table, first string, write sessionWrite) bool {
		t.Helper()
		other := earlier
		if first == earlier {
			other = lowerID
		}
		holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		if _, err := holder.Exec(ctx, "select from "+table+" where id = $1::uuid for update", first); err != nil {
			t.Fatal(err)
		}
		tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		finish := sessionWriter{name: "a write of two rows of " + table, tx: tx, pid: pid, write: write}.
			writeBehind(t, ctx, database, sessionWriter{name: "the holder of the first row", tx: holder, pid: holderPID})
		_, err := holder.Exec(ctx, "select from "+table+" where id = $1::uuid for update nowait", other)
		taken := ReadSQLState(err).Is(pgerrcode.LockNotAvailable)
		if err != nil && !taken {
			t.Fatal(err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		finish()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		return taken
	}
	for _, row := range []struct {
		name, table, first string
		write              sessionWrite
	}{
		{"the function's comments", "comments", lowerID, comments},
		{"the comments of a document that moves", "comments", lowerID, move},
		{"the function's results", "check_results", earlier, results},
		{"the results of a document that moves", "check_results", earlier, move},
		{"the function's messages", "messages", earlier, messages},
	} {
		t.Run(row.name, func(t *testing.T) {
			if takesOther(t, row.table, row.first, row.write) {
				t.Errorf("the other row of %s is taken before %s", row.table, row.first)
			}
		})
	}
	t.Run("control: a function that takes its rows by id alone", func(t *testing.T) {
		changeRow(t, database, `do $$ begin
			execute replace(pg_get_functiondef('public.dispatch_lock_graph_inputs'::regproc), 'order by p."created_at", p."id"', 'order by p."id"');
		end $$`)
		if !takesOther(t, "messages", earlier, messages) || !takesOther(t, "check_results", earlier, results) {
			t.Error("the probe does not see a lower id that is taken before an earlier row")
		}
	})
}

func TestGraphSourceLocksTakeEveryKindInOneOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	const (
		held, unnamed = "97000000-0000-4000-8000-000000000011", "97000000-0000-4000-8000-000000000012"
		second        = "97000000-0000-4000-8000-000000000010"
	)
	author := map[string]any{"kind": "user", "id": "source-writer"}
	for index, id := range []string{held, unnamed} {
		plant(t, database, "agent_sessions", map[string]any{"id": id})
		plant(t, database, "artifacts", map[string]any{"id": id, "project_key": "EVERY", "issue_key": "EVERY-1", "slug": id, "ref_key": "EVERY-1/" + id, "kind": "doc"})
		plant(t, database, "asks", map[string]any{"id": id, "issue_key": "EVERY-1", "author": author})
		plant(t, database, "comments", map[string]any{"id": id, "issue_key": "EVERY-1", "author": author, "created_at": "2026-01-01T00:00:00Z"})
		plant(t, database, "check_results", map[string]any{"id": id, "issue_key": "EVERY-1", "commit_sha": strings.Repeat("a", 40), "verdict": "fail"})
		plant(t, database, "components", map[string]any{"project_key": "EVERY", "id": id})
		plant(t, database, "handoffs", map[string]any{"id": id, "issue_key": "EVERY-1", "phase": "first", "version": index + 1})
		plant(t, database, "messages", map[string]any{"id": id, "issue_key": "EVERY-1", "author": author})
		plant(t, database, "graph_nodes", map[string]any{"kind": "issue", "id": id})
	}
	plant(t, database, "comments", map[string]any{"id": second, "issue_key": "EVERY-1", "author": author, "created_at": "2026-01-02T00:00:00Z"})
	type source struct{ name, lock string }
	row := func(table, id string) source {
		return source{table + " " + id, "select from public." + table + " where id = '" + id + "' for update"}
	}
	order := []source{
		{"the first use of an absent session", fmt.Sprintf("select pg_advisory_xact_lock(%d, hashtext('0-absent'))", SessionLockNamespace)},
		row("agent_sessions", held), row("artifacts", held), row("asks", held), row("comments", second), row("comments", held),
		row("check_results", held), row("handoffs", held), row("messages", held), row("graph_nodes", held),
	}
	id := uuid.MustParse(held)
	inputs := GraphSourceLockInputs{
		NodeKinds: []string{"component", "session", "session"}, NodeIDs: []string{"EVERY/" + held, held, "0-absent"}, NodeProjects: []*string{nil, nil, nil},
		TupleFromKinds: []string{"issue"}, TupleFromIDs: []string{"EVERY-1"}, TupleKinds: []string{"mentions"},
		TupleToKinds: []string{"comment"}, TupleToIDs: []string{second},
		RefFromKinds: []string{"ask"}, RefFromIDs: []string{held}, RefToKinds: []string{"result"}, RefToIDs: []string{held},
		DocumentIDs: []uuid.UUID{id}, DocumentToKinds: []string{"handoff"}, DocumentToIDs: []string{held},
		AskIDs: []uuid.UUID{id}, AskToKinds: []string{""}, AskToIDs: []string{""},
		CommentIDs: []uuid.UUID{id}, CommentToKinds: []string{"issue"}, CommentToIDs: []string{held},
		MessageIDs: []uuid.UUID{id}, MessageToKinds: []string{""}, MessageToIDs: []string{""},
	}
	requireTaken := func(when string, of source, want bool) {
		t.Helper()
		probe, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		defer probe.Rollback(ctx)
		if _, err := probe.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
			t.Fatal(err)
		}
		tag, err := probe.Exec(ctx, of.lock)
		taken := ReadSQLState(err).Is(pgerrcode.LockNotAvailable)
		if !taken && (err != nil || tag.RowsAffected() != 1) {
			t.Fatalf("probe %s: %d rows, %v", of.name, tag.RowsAffected(), err)
		}
		if taken != want {
			t.Errorf("%s, %s is locked: %t, want %t", when, of.name, taken, want)
		}
	}
	for at, step := range order {
		holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		if tag, err := holder.Exec(ctx, step.lock); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold %s: %d rows, %v", step.name, tag.RowsAffected(), err)
		}
		tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		writer := sessionWriter{name: "a lock of every kind", tx: tx, pid: pid, write: func(ctx context.Context, tx pgx.Tx) error {
			return LockGraphSources(ctx, tx, OwnerStatesDerivedGraph, inputs)
		}}
		finish := writer.writeBehind(t, ctx, database, sessionWriter{name: "the holder of " + step.name, tx: holder, pid: holderPID})
		for index, other := range order {
			if index != at {
				requireTaken("while the function waits for "+step.name, other, index < at)
			}
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		finish()
		for _, taken := range order {
			requireTaken("after the function returned", taken, true)
		}
		for _, table := range []string{"agent_sessions", "artifacts", "asks", "comments", "check_results", "components", "handoffs", "messages", "graph_nodes"} {
			requireTaken("after the function returned", row(table, unnamed), false)
		}
		// A component never changes its project (FixedKeys), and a lock on it would deadlock with an import of its architecture.
		requireTaken("after the function returned", row("components", held), false)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGraphSourceLocksTouchOnlyTheTablesThatTheirInputsName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	const id = "97000000-0000-4000-8000-000000000021"
	ids := []uuid.UUID{uuid.MustParse(id)}
	node := func(kind, id string) GraphSourceLockInputs {
		return GraphSourceLockInputs{NodeKinds: []string{kind}, NodeIDs: []string{id}, NodeProjects: []*string{nil}}
	}
	tuple := func(fromKind, toKind, toID string) GraphSourceLockInputs {
		return GraphSourceLockInputs{
			TupleFromKinds: []string{fromKind}, TupleFromIDs: []string{id}, TupleKinds: []string{"mentions"},
			TupleToKinds: []string{toKind}, TupleToIDs: []string{toID},
		}
	}
	for _, row := range []struct {
		name   string
		inputs GraphSourceLockInputs
		tables []string
	}{
		{"no input", GraphSourceLockInputs{}, []string{}},
		{"a node with no source", node("issue", "NAMED-1"), []string{}},
		{"a session node", node("session", id), []string{"agent_sessions", "graph_nodes"}},
		{"a document node", node("artifact", id), []string{"artifacts"}},
		{"an ask node", node("ask", id), []string{"asks"}},
		{"a comment node", node("comment", id), []string{"comments"}},
		{"a result node", node("result", id), []string{"check_results"}},
		{"a component node, whose project is fixed", node("component", "NAMED/"+id), []string{}},
		{"a handoff node", node("handoff", id), []string{"handoffs"}},
		{"a message node", node("message", id), []string{"messages"}},
		{"a block node of a comment", node("comment_block", "comment/"+id+"#b"), []string{"artifacts", "comments"}},
		{"a value of an issue", tuple("issue", "value", "live"), []string{"graph_nodes"}},
		{"a tuple to a component, whose project is fixed", tuple("issue", "component", "NAMED/"+id), []string{"graph_nodes"}},
		{"a tuple to a handoff, which moves with its issue", tuple("issue", "handoff", id), []string{"graph_nodes", "handoffs"}},
		{"a reference to a handoff", GraphSourceLockInputs{
			RefFromKinds: []string{"issue"}, RefFromIDs: []string{"NAMED-1"}, RefToKinds: []string{"handoff"}, RefToIDs: []string{id},
		}, []string{"graph_nodes", "handoffs"}},
		{"a document with no reference", GraphSourceLockInputs{DocumentIDs: ids, DocumentToKinds: []string{""}, DocumentToIDs: []string{""}}, []string{"artifacts"}},
		{"an ask with no reference", GraphSourceLockInputs{AskIDs: ids, AskToKinds: []string{""}, AskToIDs: []string{""}}, []string{"asks"}},
		{"a comment with no reference", GraphSourceLockInputs{CommentIDs: ids, CommentToKinds: []string{""}, CommentToIDs: []string{""}}, []string{"comments"}},
		{"a message with a result", GraphSourceLockInputs{MessageIDs: ids, MessageToKinds: []string{"result"}, MessageToIDs: []string{id}}, []string{"check_results", "graph_nodes", "messages"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := tx.Exec(ctx, graphSourceLockStatement, row.inputs.args()...); err != nil {
				t.Fatal(err)
			}
			var tables []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct held.relname::text order by held.relname::text), '{}')
				from pg_locks l join pg_class held on held.oid = l.relation
				where l.pid = pg_backend_pid() and held.relkind in ('r', 'p') and held.relnamespace = 'public'::regnamespace`).Scan(&tables); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tables, row.tables) {
				t.Errorf("the function locked the tables %v, want %v", tables, row.tables)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGraphSourceLockFunctionRejectsTheReadLoginAndPublic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openContentReaderGrantStore(t, 20261225163050)
	migrateSubset(t, ctx, database, migrationFiles, func(version int) bool {
		return version >= 20261225163050
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []string{
		`create role dispatch_reader login nosuperuser nocreatedb nocreaterole noinherit noreplication nobypassrls`,
		`grant dispatch_reader to current_user with set true, inherit false`,
		`grant usage on schema public to dispatch_reader`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"dispatch_reader", "dispatch_app"} {
		probe, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := probe.Exec(ctx, "set local role "+pgx.Identifier{role}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		_, err = probe.Exec(ctx, graphSourceLockStatement, (GraphSourceLockInputs{}).args()...)
		if role == "dispatch_reader" && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("read login executed the lock-only helper: %v", err)
		}
		if role == "dispatch_app" && err != nil {
			t.Fatalf("request role could not execute the lock-only helper: %v", err)
		}
		if err := probe.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var public bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pg_catalog.pg_proc p,
		lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
		where p.oid = to_regprocedure($1) and a.grantee = 0 and a.privilege_type = 'EXECUTE'
	)`, graphSourceLockIdentity).Scan(&public); err != nil || public {
		t.Fatalf("PUBLIC can execute the lock-only helper: allowed=%t error=%v", public, err)
	}
	if _, err := tx.Exec(ctx, graphSourceLockStatement, (GraphSourceLockInputs{}).args()...); err != nil {
		t.Fatalf("owner could not execute the lock-only helper: %v", err)
	}
}

func seedGraphLockComments(t *testing.T, database *Store) [2]string {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('LOCKSRC', 'Source locks', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('LOCKSRC-1', 'LOCKSRC', 1, 'Source locks', '{"kind":"user","id":"alice"}', 'a')`)
	ids := [2]string{"ffffffff-ffff-4fff-8fff-fffffffffff0", "00000000-0000-4000-8000-000000000001"}
	for index, id := range ids {
		changeRow(t, database, `insert into comments (id, issue_key, author, body, created_at) values ($1::uuid, 'LOCKSRC-1', '{"kind":"user","id":"alice"}', 'Source lock body', '2020-01-01'::timestamptz + make_interval(days => $2))`, id, index)
	}
	return ids
}

func graphLockCaller(t *testing.T, ctx context.Context, tx pgx.Tx) [6]string {
	t.Helper()
	var got [6]string
	if err := tx.QueryRow(ctx, `select current_user::text,
		current_setting('dispatch.viewer_sees', true), current_setting('dispatch.viewer_person', true),
		current_setting('dispatch.viewer_session', true), current_setting('dispatch.viewer_project', true),
		current_setting('dispatch.viewer_open', true)`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
		t.Fatal(err)
	}
	return got
}
