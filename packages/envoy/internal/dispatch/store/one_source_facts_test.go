package store

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandBarFollowsGraph = 20261230193000
	commandBarCompared     = 20261230193001
)

const (
	factsRequest      = "30000000-0000-4000-8000-000000000001"
	factsRun          = "40000000-0000-4000-8000-000000000001"
	factsNewRun       = "40000000-0000-4000-8000-000000000002"
	factsNewRequest   = "30000000-0000-4000-8000-000000000002"
	factsOther        = "50000000-0000-4000-8000-000000000001"
	factsAsker        = `{"id":"s1","kind":"session","owner":"Alice@example.com"}`
	factsAskedAt      = "2026-12-01T10:00:00.123456Z"
	factsRequestGuard = "going_requests_follow_graph"
	factsRunGuard     = "going_runs_follow_graph"
)

func requestNodeSQL(id string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, attributes) values
		('interaction', '` + id + `', 'interaction', 'author', 'live', '` + factsAskedAt + `', '` + factsAsker + `', 0, 'BAR',
		 '{"words":"why","ends_at":"2026-12-01T10:01:00.123456Z","source":"going_requests"}');`
}

func runNodeSQL(id, conversation string) string {
	return runNodeAloneSQL(id, conversation) + conversationFactSQL(id, conversation)
}

func runNodeAloneSQL(id, conversation string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, attributes) values
		('interaction', '` + id + `', 'interaction', 'author', 'live', '` + factsAskedAt + `', '{"id":"alice@example.com","kind":"user","proven":true}', 0,
		 '{"source":"going_runs","conversation":"` + conversation + `"}');`
}

func conversationFactSQL(id, conversation string) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('interaction', '` + id + `', 'conversation', 'value', '` + conversation + `', '` + factsAskedAt + `', '{}', 0);`
}

func partFactSQL(id, sequence, name, data string) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('interaction', '` + id + `', 'frame', 'value', jsonb_build_object('sequence', ` + sequence + `, 'name', '` + name + `', 'data', '` + data + `'::jsonb)::text, '` + factsAskedAt + `', '{}', 0);`
}

const (
	factsRequestRow = `insert into going_requests (id, author, project, words, created_at, ends_at, card_person) values
		('` + factsRequest + `', '` + factsAsker + `', 'BAR', 'why', '` + factsAskedAt + `', '2026-12-01T10:01:00.123456Z', 'alice@example.com');`
	factsRunRow = `insert into going_runs (id, author_login, words, created_at, conversation_id, state) values
		('` + factsRun + `', 'alice@example.com', 'do it', '` + factsAskedAt + `', '` + factsRun + `', 'queued');`
	factsPartRow = `insert into going_events (request_id, sequence, name, data, created_at) values ('` + factsRequest + `', 1, 'text', '{"text":"because"}', '` + factsAskedAt + `');`
)

func seedCommandBar(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed a short answer and a queued run", `
		insert into projects (key, name, default_assignee) values ('BAR', 'Bar', 'alice@example.com'), ('ELSE', 'Else', 'alice@example.com');`+
		requestNodeSQL(factsRequest)+factsRequestRow+partFactSQL(factsRequest, "1", "text", `{"text":"because"}`)+factsPartRow+
		conversationFactSQL(factsRun, factsOther)+runNodeSQL(factsRun, factsRun)+factsRunRow)
}

const filledRunRowSQL = `insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', null, 'w', null, null);`

func newRunRowSQL(conversation string) string {
	return `insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', 'alice@example.com', 'w', '` + factsAskedAt + `', '` + conversation + `');`
}

const factsOlderServerWrites = `insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', 'alice@example.com', 'w', '` + factsAskedAt + `', '` + factsNewRun + `');`

func commandBarOf(t *testing.T, database *Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(E'\n',
		(select string_agg(to_jsonb(r)::text, E'\n' order by r.id) from going_requests r),
		(select string_agg(to_jsonb(r)::text, E'\n' order by r.id) from going_runs r),
		(select string_agg(to_jsonb(e)::text, E'\n' order by e.request_id, e.sequence) from going_events e),
		(select string_agg(to_jsonb(n)::text, E'\n' order by n.id) from graph_nodes n where n.kind = 'interaction'),
		(select string_agg(to_jsonb(f)::text, E'\n' order by f.seq) from graph_tuples f where f.from_kind = 'interaction'))`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func commitOf(ctx context.Context, database *Store, statements string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statements)
		return err
	})
}

func requireGuardRefused(t *testing.T, err error, constraint, id string) {
	t.Helper()
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.CheckViolation || refused.ConstraintName != constraint {
		t.Fatalf("the commit answered %v, want a check violation of %s", err, constraint)
	}
	if !strings.HasPrefix(refused.Message, constraint+": ") || !strings.Contains(refused.Message, id) {
		t.Errorf("the message is %q, want it to begin with %s and to name %s", refused.Message, constraint, id)
	}
}

func TestOneSourceFactsRefusedWhereOneSideChangesAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	request, run := `where id = '`+factsRequest+`'`, `where id = '`+factsRun+`'`
	conversation := `where from_kind = 'interaction' and from_id = '` + factsRun + `' and kind = 'conversation'`
	for _, test := range []struct{ name, write, constraint, id string }{
		{"a short answer without a node", `insert into going_requests (id, author, project, words, ends_at) values ('` + factsNewRequest + `', '{}', '', 'w', now())`, factsRequestGuard, factsNewRequest},
		{"a new short answer with another author", requestNodeSQL(factsNewRequest) + `insert into going_requests (id, author, words, ends_at) values ('` + factsNewRequest + `', '{"kind":"user","id":"bob@example.com"}', 'w', now())`, factsRequestGuard, factsNewRequest},
		{"a new short answer with another project", requestNodeSQL(factsNewRequest) + `insert into going_requests (id, project, words, ends_at) values ('` + factsNewRequest + `', 'ELSE', 'w', now())`, factsRequestGuard, factsNewRequest},
		{"the author of a short answer", `update going_requests set author = '{"kind":"user","id":"bob@example.com"}' ` + request, factsRequestGuard, factsRequest},
		{"the project of a short answer", `update going_requests set project = 'ELSE' ` + request, factsRequestGuard, factsRequest},
		{"the id of a short answer", `delete from going_events; update going_requests set id = '` + factsNewRequest + `' ` + request, factsRequestGuard, factsNewRequest},
		{"the author on the node of a short answer", `update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}' ` + request, factsRequestGuard, factsRequest},
		{"the project on the node of a short answer", `update graph_nodes set project_key = 'ELSE' ` + request, factsRequestGuard, factsRequest},
		{"the node of a short answer removed", `delete from graph_nodes ` + request, factsRequestGuard, factsRequest},
		{"the node of a short answer under another id", `update graph_nodes set id = '` + factsOther + `' ` + request, factsRequestGuard, factsRequest},
		{"the node of a short answer under another kind", `update graph_nodes set kind = 'x' ` + request, factsRequestGuard, factsRequest},
		{"a queued run without a node", `insert into going_runs (id, author_login, words) values ('` + factsNewRun + `', 'alice@example.com', 'w')`, factsRunGuard, factsNewRun},
		{"a new queued run of another person", runNodeSQL(factsNewRun, factsRun) + `insert into going_runs (id, author_login, words, created_at) values ('` + factsNewRun + `', 'bob@example.com', 'w', null)`, factsRunGuard, factsNewRun},
		{"a new queued run of another time", runNodeSQL(factsNewRun, factsRun) + `insert into going_runs (id, words) values ('` + factsNewRun + `', 'w')`, factsRunGuard, factsNewRun},
		{"a new queued run in another conversation", runNodeSQL(factsNewRun, factsRun) + `insert into going_runs (id, words, created_at, conversation_id) values ('` + factsNewRun + `', 'w', null, '` + factsNewRun + `')`, factsRunGuard, factsNewRun},
		{"the person of a queued run", `update going_runs set author_login = 'bob@example.com' ` + run, factsRunGuard, factsRun},
		{"the time of a queued run", `update going_runs set created_at = now() ` + run, factsRunGuard, factsRun},
		{"the conversation of a queued run", `update going_runs set conversation_id = '` + factsOther + `' ` + run, factsRunGuard, factsRun},
		{"the person on the node of a queued run", `update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}' ` + run, factsRunGuard, factsRun},
		{"the person on the node of a queued run made a session of that name", `update graph_nodes set made_by = '{"kind":"session","id":"alice@example.com","owner":"bob@example.com"}' ` + run, factsRunGuard, factsRun},
		{"the time on the node of a queued run", `update graph_nodes set made_at = now() ` + run, factsRunGuard, factsRun},
		{"the conversation on the node of a queued run", `update graph_nodes set attributes = attributes || '{"conversation":"` + factsOther + `"}' ` + run, factsRunGuard, factsRun},
		{"a newer fact with another conversation", conversationFactSQL(factsRun, factsOther), factsRunGuard, factsRun},
		{"a fact with another conversation after its run", runNodeSQL(factsNewRun, factsRun) + newRunRowSQL(factsRun) + `set constraints all immediate;` + conversationFactSQL(factsNewRun, factsOther), factsRunGuard, factsNewRun},
		{"a run in another conversation than its fact", runNodeSQL(factsNewRun, factsRun) + `set constraints all immediate;` + newRunRowSQL(factsOther), factsRunGuard, factsNewRun},
		{"a run whose node states another conversation than its fact", runNodeAloneSQL(factsNewRun, factsOther) + conversationFactSQL(factsNewRun, factsRun) + newRunRowSQL(factsRun), factsRunGuard, factsNewRun},
		{"a new fact that ends the conversation", strings.Replace(strings.Replace(conversationFactSQL(factsRun, factsRun), `source_event)`, `source_event, asserted)`, 1), `0);`, `1, false);`, 1), factsRunGuard, factsRun},
		{"another conversation for a run whose state changes too", `update going_runs set state = 'stopped' ` + run + `;` + conversationFactSQL(factsRun, factsOther), factsRunGuard, factsRun},
		{"a run that says nothing, with two conversations in the graph", runNodeAloneSQL(factsNewRun, factsOther) + conversationFactSQL(factsNewRun, factsNewRun) + filledRunRowSQL, factsRunGuard, factsNewRun},
		{"a run that says nothing, without a fact", runNodeAloneSQL(factsNewRun, factsNewRun) + filledRunRowSQL, factsRunGuard, factsNewRun},
		{"a run that says nothing, with a word for a conversation", runNodeSQL(factsNewRun, "word") + filledRunRowSQL, factsRunGuard, factsNewRun},
		{"a changed fact about the conversation", `update graph_tuples set to_id = '` + factsOther + `' ` + conversation, factsRunGuard, factsRun},
		{"an older fact about the conversation made the newest", `update graph_tuples set seq = nextval('graph_tuples_seq_seq') ` + conversation + ` and to_id = '` + factsOther + `'`, factsRunGuard, factsRun},
		{"an ended fact about the conversation", `update graph_tuples set asserted = false ` + conversation, factsRunGuard, factsRun},
		{"a fact about the conversation given to another item", `update graph_tuples set from_id = '` + factsOther + `' ` + conversation, factsRunGuard, factsRun},
		{"a removed fact about the conversation", `delete from graph_tuples ` + conversation, factsRunGuard, factsRun},
		{"the source on the node of a short answer", `update graph_nodes set attributes = attributes || '{"source":"going_runs"}' ` + request, factsRequestGuard, factsRequest},
		{"the source on the node of a queued run", `update graph_nodes set attributes = attributes || '{"source":"going_requests"}' ` + run, factsRunGuard, factsRun},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := commandBarOf(t, database)
			requireGuardRefused(t, commitOf(t.Context(), database, test.write), test.constraint, test.id)
			if after := commandBarOf(t, database); after != before {
				t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestANewRowReadsTheGraphOnce(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	for _, test := range []struct {
		name, graph, row string
		facts, runs      int64
	}{
		{"a queued run", runNodeSQL(factsNewRun, factsNewRun), filledRunRowSQL, 1, 1},
		{"a short answer", requestNodeSQL(factsNewRequest), `insert into going_requests (id, words, ends_at) values ('` + factsNewRequest + `', 'w', now())`, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			write := func(sql string) map[string]int64 {
				t.Helper()
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
				rows, err := tx.Query(t.Context(), `select relname::text, coalesce(seq_scan, 0) + coalesce(idx_scan, 0) from pg_stat_xact_user_tables
					where schemaname = 'public' and relname in ('graph_nodes', 'graph_tuples', 'going_runs', 'going_requests')`)
				if err != nil {
					t.Fatal(err)
				}
				counts := map[string]int64{}
				var table string
				var count int64
				if _, err := pgx.ForEachRow(rows, []any{&table, &count}, func() error { counts[table] = count; return nil }); err != nil {
					t.Fatal(err)
				}
				return counts
			}
			before, filled := write(test.graph), write(test.row)
			if nodes, facts := filled["graph_nodes"]-before["graph_nodes"], filled["graph_tuples"]-before["graph_tuples"]; nodes != 1 || facts != 0 {
				t.Errorf("the fill reads %d nodes and %d facts, want the node alone", nodes, facts)
			}
			after := write(`set constraints all immediate`)
			for table, want := range map[string]int64{"graph_nodes": 1, "graph_tuples": test.facts, "going_runs": test.runs, "going_requests": 0} {
				if got := after[table] - filled[table]; got != want {
					t.Errorf("the guards read %s %d times, want %d", table, got, want)
				}
			}
		})
	}
}

func TestOneSourceFactsPassWhereBothSidesAgree(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, write, read, want string }{
		{"a short answer that says nothing gets both from its node",
			requestNodeSQL(factsNewRequest) + `insert into going_requests (id, author, project, words, ends_at) values ('` + factsNewRequest + `', null, null, 'w', now())`,
			`select author::text || ' ' || project from going_requests where id = '` + factsNewRequest + `'`,
			`{"id": "s1", "kind": "session", "owner": "Alice@example.com"} BAR`},
		{"a short answer whose node names no project gets an empty text",
			strings.Replace(requestNodeSQL(factsNewRequest), `'BAR'`, `null`, 1) + `insert into going_requests (id, author, project, words, ends_at) values ('` + factsNewRequest + `', null, null, 'w', now())`,
			`select '[' || project || ']' from going_requests where id = '` + factsNewRequest + `'`, `[]`},
		{"a queued run that says nothing gets all three from its node",
			runNodeSQL(factsNewRun, factsRun) + `insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', null, 'w', null, null)`,
			`select concat_ws(' ', author_login, created_at = '` + factsAskedAt + `', conversation_id) from going_runs where id = '` + factsNewRun + `'`,
			`alice@example.com t ` + factsRun},
		{"a queued run before its node, as the release before writes it",
			`insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', 'alice@example.com', 'w', '` + factsAskedAt + `', '` + factsRun + `');` + runNodeSQL(factsNewRun, factsRun),
			`select count(*)::text from going_runs`, `2`},
		{"a first run without a conversation is its own",
			runNodeSQL(factsNewRun, factsNewRun) + `insert into going_runs (id, author_login, words, created_at) values ('` + factsNewRun + `', 'alice@example.com', 'w', '` + factsAskedAt + `'); update going_runs set conversation_id = null where id = '` + factsNewRun + `'`,
			`select (conversation_id is null)::text from going_runs where id = '` + factsNewRun + `'`, `true`},
		{"both sides changed together",
			`update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}' where id = '` + factsRun + `'; update going_runs set author_login = 'bob@example.com' where id = '` + factsRun + `'`,
			`select author_login from going_runs`, `bob@example.com`},
		{"both sides removed together",
			`delete from graph_nodes where kind = 'interaction'; delete from graph_tuples where from_kind = 'interaction'; delete from going_requests; delete from going_runs`,
			`select count(*)::text from (select id from going_requests union all select id from going_runs) left_over`, `0`},
		{"a node and its row removed while the facts stay",
			`delete from graph_nodes where id = '` + factsRun + `'; delete from going_runs`,
			`select count(*)::text from graph_tuples where from_kind = 'interaction' and kind = 'conversation'`, `2`},
		{"a fact about the conversation of no node", conversationFactSQL(factsNewRun, factsRun),
			`select count(*)::text from graph_tuples where from_id = '` + factsNewRun + `'`, `1`},
		{"a run that is gone for the reader", `update graph_nodes set state = 'gone' where kind = 'interaction'`,
			`select count(*)::text from going_requests`, `1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			if err := commitOf(t.Context(), database, test.write); err != nil {
				t.Fatalf("the commit was refused: %v", err)
			}
			var got string
			if err := database.Pool.QueryRow(t.Context(), test.read).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("read %q, want %q", got, test.want)
			}
		})
	}
}

func TestOneSourceFactsStartNoFunctionForAnotherItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	const started = "a guard started"
	starts := func(t *testing.T, statements string) bool {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		for _, guard := range []string{"graph_nodes_interaction_guard", "graph_tuples_interaction_guard"} {
			if _, err := tx.Exec(t.Context(), `create or replace function `+guard+`() returns trigger language plpgsql as $$ begin raise exception '`+started+`'; end $$`); err != nil {
				t.Fatalf("replace %s: %v", guard, err)
			}
		}
		_, err = tx.Exec(t.Context(), statements+`;set constraints all immediate`)
		if err != nil && !strings.Contains(err.Error(), started) {
			t.Fatalf("%s: %v", statements, err)
		}
		return err != nil
	}
	conversation := ` where from_kind = 'interaction' and from_id = '` + factsRun + `' and kind = 'conversation'`
	for _, test := range []struct {
		name, write string
		starts      bool
	}{
		{"another item", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('issue', 'BAR-1', 'issue', 'project', 'live', now(), '{}', 0);
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('issue', 'BAR-1', 'conversation', 'value', 'x', now(), '{}', 0);
			update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}', project_key = 'ELSE' where kind = 'issue';
			update graph_tuples set to_id = 'y' where from_kind = 'issue';
			delete from graph_tuples where from_kind = 'issue'; delete from graph_nodes where kind = 'issue'`, false},
		{"a part of a short answer", partFactSQL(factsRequest, "2", "text", `{}`), false},
		{"the protection keys of the facts", `update graph_tuples set project_key = 'BAR', owner = 'person:alice@example.com', parties = '{person:alice@example.com}'` + conversation + `;
			update graph_nodes set owner = 'person:alice@example.com', parties = '{person:alice@example.com}' where kind = 'interaction'`, false},
		{"the state of a short answer", `update graph_nodes set state = 'gone' where kind = 'interaction'`, false},
		{"a fact about the conversation", conversationFactSQL(factsRun, factsRun), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := starts(t, test.write); got != test.starts {
				t.Errorf("the write starts a guard: %t, want %t", got, test.starts)
			}
		})
	}
}

func TestOneSourceFactsLetTheSecondOfTwoWritersSeeTheFirst(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := first.Exec(t.Context(), `
		update graph_nodes set attributes = attributes || '{"conversation":"`+factsOther+`"}' where id = '`+factsRun+`';`+
		conversationFactSQL(factsRun, factsOther)+`
		update going_runs set conversation_id = '`+factsOther+`' where id = '`+factsRun+`';
		set constraints all immediate`); err != nil {
		t.Fatal(err)
	}
	second, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(context.WithoutCancel(t.Context())) }()
	var backend int32
	if err := second.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Exec(t.Context(), conversationFactSQL(factsRun, factsRun)); err != nil {
		t.Fatal(err)
	}
	committed := make(chan error, 1)
	go func() { committed <- second.Commit(context.WithoutCancel(t.Context())) }()
	testwait.Until(t, "the second writer's guard to wait for the first writer's guard", func() (struct{}, bool) {
		select {
		case err := <-committed:
			t.Fatalf("the second writer committed beside the open first one: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1)) > 0`, backend).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, waiting
	})
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireGuardRefused(t, <-committed, factsRunGuard, factsRun)
}

type factsWriter struct {
	tx      pgx.Tx
	backend int32
	ended   chan struct{}
	err     error
}

func openFactsWriter(t *testing.T, database *Store, statements string) *factsWriter {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	writer := &factsWriter{tx: tx, ended: make(chan struct{})}
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&writer.backend); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), statements); err != nil {
		t.Fatal(err)
	}
	return writer
}

func (writer *factsWriter) untilItEndsOrWaits(t *testing.T, database *Store, end func() error) {
	t.Helper()
	go func() {
		defer close(writer.ended)
		writer.err = end()
	}()
	testwait.Until(t, "a writer to end or to wait for the other one", func() (struct{}, bool) {
		select {
		case <-writer.ended:
			return struct{}{}, true
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1)) > 0`, writer.backend).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, waiting
	})
}

func TestOneSourceFactsHoldWhereARowIsAddedWhileItsNodeChanges(t *testing.T) {
	t.Parallel()
	const (
		newRequest = `insert into going_requests (id, author, project, words, ends_at) values ('` + factsNewRequest + `', null, null, 'w', now())`
		newRun     = `insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsNewRun + `', null, 'w', null, null)`
		newAuthor  = `update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}' where id = '` + factsNewRequest + `'`
	)
	for _, test := range []struct{ name, node, row, change, constraint, id string }{
		{"the author on the node", requestNodeSQL(factsNewRequest), newRequest, newAuthor, factsRequestGuard, factsNewRequest},
		{"the author on the node that a row moves to", requestNodeSQL(factsNewRequest),
			`delete from going_events; update going_requests set id = '` + factsNewRequest + `' where id = '` + factsRequest + `'`, newAuthor, factsRequestGuard, factsNewRequest},
		{"the node removed", requestNodeSQL(factsNewRequest), newRequest, `delete from graph_nodes where id = '` + factsNewRequest + `'`, factsRequestGuard, factsNewRequest},
		{"a fact about the conversation", runNodeSQL(factsNewRun, factsRun), newRun, conversationFactSQL(factsNewRun, factsOther), factsRunGuard, factsNewRun},
		{"a fact about the conversation of a short answer that gets a queued run",
			`update graph_nodes set attributes = attributes || '{"conversation":"` + factsRequest + `"}' where id = '` + factsRequest + `';` + conversationFactSQL(factsRequest, factsRequest),
			`insert into going_runs (id, author_login, words, created_at, conversation_id) values ('` + factsRequest + `', 's1', 'w', '` + factsAskedAt + `', '` + factsRequest + `')`,
			conversationFactSQL(factsRequest, factsOther), factsRunGuard, factsRequest},
		{"a fact about the conversation of a node that is new with its row", "", runNodeSQL(factsNewRun, factsNewRun) + factsOlderServerWrites, conversationFactSQL(factsNewRun, factsOther), factsRunGuard, factsNewRun},
	} {
		for _, order := range []struct {
			name     string
			rowFirst bool
		}{{"the row is judged first", true}, {"the graph is judged first", false}} {
			t.Run(test.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				execFixture(t, t.Context(), database, "seed a node without a row", test.node)
				first, second := openFactsWriter(t, database, test.row), openFactsWriter(t, database, test.change)
				if !order.rowFirst {
					first, second = second, first
				}
				ctx := context.WithoutCancel(t.Context())
				first.untilItEndsOrWaits(t, database, func() error {
					_, err := first.tx.Exec(ctx, `set constraints all immediate`)
					return err
				})
				second.untilItEndsOrWaits(t, database, func() error { return second.tx.Commit(ctx) })
				<-first.ended
				if first.err == nil {
					first.err = first.tx.Commit(ctx)
				}
				<-second.ended
				if (first.err == nil) == (second.err == nil) {
					t.Fatalf("the first writer answered %v and the second %v, want exactly one to commit", first.err, second.err)
				}
				requireGuardRefused(t, errors.Join(first.err, second.err), test.constraint, test.id)
			})
		}
	}
}

func TestOneSourceFactsHoldWhereTheNodeIsReplacedOrNotCommittedYet(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, seed, replace, first, last, constraint, id string }{
		{"the node is written again beside the new row, then removed", requestNodeSQL(factsNewRequest),
			`delete from graph_nodes where id = '` + factsNewRequest + `';` + requestNodeSQL(factsNewRequest),
			`insert into going_requests (id, author, project, words, ends_at) values ('` + factsNewRequest + `', null, null, 'w', now())`,
			strings.Repeat(`delete from graph_nodes where id = '`+factsNewRequest+`';`, 2), factsRequestGuard, factsNewRequest},
		{"the fact of a former node is removed beside the new node and its row",
			runNodeSQL(factsNewRun, factsNewRun) + `delete from graph_nodes where id = '` + factsNewRun + `'`, "",
			runNodeAloneSQL(factsNewRun, factsNewRun) + factsOlderServerWrites,
			`delete from graph_tuples where from_id = '` + factsNewRun + `'`, factsRunGuard, factsNewRun},
		{"the node is written again beside a fact about another conversation, then the row is added", runNodeSQL(factsNewRun, factsNewRun),
			`delete from graph_nodes where id = '` + factsNewRun + `';` + runNodeAloneSQL(factsNewRun, factsNewRun),
			conversationFactSQL(factsNewRun, factsOther), factsOlderServerWrites, factsRunGuard, factsNewRun},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			execFixture(t, t.Context(), database, "seed a node", test.seed)
			ctx := context.WithoutCancel(t.Context())
			replacing, first, last := openFactsWriter(t, database, test.replace), openFactsWriter(t, database, test.first), openFactsWriter(t, database, "")
			first.untilItEndsOrWaits(t, database, func() error {
				_, err := first.tx.Exec(ctx, `set constraints all immediate`)
				return err
			})
			replacing.untilItEndsOrWaits(t, database, func() error { return replacing.tx.Commit(ctx) })
			<-first.ended
			last.untilItEndsOrWaits(t, database, func() error {
				if _, err := last.tx.Exec(ctx, test.last); err != nil {
					return err
				}
				return last.tx.Commit(ctx)
			})
			if err := errors.Join(first.err, first.tx.Commit(ctx)); err != nil {
				t.Fatalf("the first writer: %v", err)
			}
			<-replacing.ended
			if replacing.err != nil {
				t.Fatalf("the writer of the node: %v", replacing.err)
			}
			<-last.ended
			requireGuardRefused(t, last.err, test.constraint, test.id)
		})
	}
}

func TestOneSourceFactsRefuseAFixedSnapshot(t *testing.T) {
	t.Parallel()
	const (
		rowWriter = iota
		graphWriter
	)
	type step struct {
		writer     int
		statements string
	}
	const commit = "commit"
	for _, test := range []struct {
		name, node string
		steps      []step
	}{
		{"a row is added, then a fact about its node", runNodeSQL(factsNewRun, factsNewRun), []step{
			{rowWriter, factsOlderServerWrites}, {graphWriter, conversationFactSQL(factsNewRun, factsOther)}, {rowWriter, commit}, {graphWriter, commit},
		}},
		{"a fact about a node, then its row is added", runNodeSQL(factsNewRun, factsNewRun), []step{
			{rowWriter, factsOlderServerWrites}, {graphWriter, conversationFactSQL(factsNewRun, factsOther)}, {graphWriter, commit}, {rowWriter, commit},
		}},
		{"a row moves to a conversation while the one before is stated again", "", []step{
			{rowWriter, `update graph_nodes set attributes = attributes || '{"conversation":"` + factsOther + `"}' where id = '` + factsRun + `';` + conversationFactSQL(factsRun, factsOther)},
			{graphWriter, conversationFactSQL(factsRun, factsRun)}, {graphWriter, commit},
			{rowWriter, `update going_runs set conversation_id = '` + factsOther + `' where id = '` + factsRun + `'`}, {rowWriter, commit},
		}},
	} {
		for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
			t.Run(test.name+", at "+string(level), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				execFixture(t, t.Context(), database, "seed a node without a row", test.node)
				before := commandBarOf(t, database)
				var writers [2]pgx.Tx
				var refused [2]error
				for i := range writers {
					tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
					writers[i] = tx
				}
				for _, step := range test.steps {
					if step.statements == commit {
						refused[step.writer] = writers[step.writer].Commit(t.Context())
					} else if _, err := writers[step.writer].Exec(t.Context(), step.statements); err != nil {
						t.Fatal(err)
					}
				}
				for i, name := range []string{"row", "graph"} {
					var problem *pgconn.PgError
					if !errors.As(refused[i], &problem) || problem.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.Contains(problem.Message, string(level)) {
						t.Errorf("the writer of the %s answered %v, want a refusal that names %s", name, refused[i], level)
					}
				}
				if commandBarOf(t, database) != before {
					t.Error("a writer at a fixed snapshot changed the command bar")
				}
			})
		}
	}
}

func TestOneSourceFactsWaitForNoWriterOfTheNodeOrTheRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	execFixture(t, t.Context(), database, "seed a node without a row", runNodeSQL(factsNewRun, factsNewRun))
	openFactsWriter(t, database, `update graph_nodes set state = 'gone' where kind = 'interaction'; update going_requests set words = 'x'; update going_runs set words = 'x'`)
	for _, test := range []struct{ name, write string }{
		{"a fact about a short answer", conversationFactSQL(factsRequest, factsRun)},
		{"a fact about a queued run", conversationFactSQL(factsRun, factsRun)},
		{"a new row", factsOlderServerWrites},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := commitOf(t.Context(), database, `set local lock_timeout = '1s';`+test.write); err != nil {
				t.Errorf("a write beside an open writer of the nodes and the rows: %v", err)
			}
		})
	}
}

func TestOneSourceFactsStopTheMigrationAtARowThatDiffers(t *testing.T) {
	t.Parallel()
	comparison, err := fs.ReadFile(migrationFiles, "migrations/20261230193001_command_bar_compared.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	database := openTestStore(t)
	seedCommandBar(t, database)
	request, run := ` where id = '`+factsRequest+`'`, ` where id = '`+factsRun+`'`
	partOf := func(sequence, name, data string) string {
		return partFactSQL(factsRequest, sequence, name, data) + `insert into going_events (request_id, sequence, name, data, created_at) values ('` +
			factsRequest + `', ` + sequence + `, '` + name + `', '` + data + `', '` + factsAskedAt + `');`
	}
	var whiteSpace strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for letter := rune(span.Lo); letter <= rune(span.Hi); letter += rune(span.Stride) {
			whiteSpace.WriteRune(letter)
		}
	}
	quoted, err := json.Marshal(whiteSpace.String() + "Alice@Example.com" + whiteSpace.String())
	if err != nil {
		t.Fatal(err)
	}
	cardOf := func(author, login string) string {
		return `update graph_nodes set made_by = '` + author + `'` + request + `;
			update going_requests set author = '` + author + `', card_person = '` + model.CanonicalLogin(login) + `'` + request
	}
	migrating, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = migrating.Close(context.WithoutCancel(t.Context())) })
	for _, test := range []struct{ name, write, want string }{
		{"every row equal to the graph", `select 1`, ``},
		{"a short answer without a node", `delete from graph_nodes` + request, `short answer ` + factsRequest + ` has no node`},
		{"another author", `update going_requests set author = '{"kind":"user","id":"alice@example.com"}'` + request, `short answer ` + factsRequest + ` differs from the graph: author`},
		{"another project", `update going_requests set project = 'ELSE'` + request, `short answer ` + factsRequest + ` differs from the graph: project`},
		{"other words", `update going_requests set words = 'when'` + request, `short answer ` + factsRequest + ` differs from the graph: words`},
		{"another time and end", `update going_requests set created_at = now(), ends_at = now()` + request, `short answer ` + factsRequest + ` differs from the graph: created_at, ends_at`},
		{"a short answer from before the card had a person", `update going_requests set card_person = null` + request, ``},
		{"an owner with every white space around the login", cardOf(`{"id":"s1","kind":"session","owner":`+string(quoted)+`}`, "alice@example.com"), ``},
		{"a person with every white space around the login", cardOf(`{"id":`+string(quoted)+`,"kind":"user"}`, "alice@example.com"), ``},
		{"a login with a letter outside ASCII", cardOf(`{"id":"\u00c9lodie@Example.com","kind":"user"}`, "Élodie@Example.com"), ``},
		{"another person of the card", `update going_requests set card_person = 'session:s1'` + request, `short answer ` + factsRequest + ` differs from the graph: card_person`},
		{"another part", `update going_events set data = '{"text":"no"}'`, `part 1 of short answer ` + factsRequest + ` differs from the graph`},
		{"a part of another time", `update going_events set created_at = now()`, `part 1 of short answer ` + factsRequest + ` differs from the graph`},
		{"parts that stand in another order", partOf("3", "text", `{"text":"c"}`) + partOf("2", "text", `{"text":"b"}`), `part 2 of short answer ` + factsRequest + ` stands after part 3 in the graph`},
		{"an item that is stored as a source", `insert into going_request_sources (request_id, kind, item_id) values ('` + factsRequest + `', 'issue', 'BAR-1');` + partOf("2", "item", `{"kind":"issue","id":"BAR-1"}`), ``},
		{"an item that is not stored as a source", partOf("2", "item", `{"kind":"issue","id":"BAR-1"}`), `part 2 of short answer ` + factsRequest + ` cites an item that is not stored as its source`},
		{"a part that the graph lacks", `insert into going_events (request_id, sequence, name, data) values ('` + factsRequest + `', 2, 'end', '{}')`, `part 2 of short answer ` + factsRequest + ` differs from the graph`},
		{"a part that the table lacks", partFactSQL(factsRequest, "2", "end", `{}`), `part 2 of short answer ` + factsRequest + ` differs from the graph`},
		{"a part that the graph states twice", partFactSQL(factsRequest, "1", "text", `{"text":"because"}`), `part 1 of short answer ` + factsRequest + ` stands after part 1 in the graph`},
		{"a part without a number that the graph states twice", partFactSQL(factsRequest, "null", "end", `{}`) + partFactSQL(factsRequest, "null", "end", `{}`),
			`part without a number of short answer ` + factsRequest + ` differs from the graph; part without a number of short answer ` + factsRequest + ` differs from the graph`},
		{"a part without a number in the graph", partFactSQL(factsRequest, "null", "end", `{}`), `part without a number of short answer ` + factsRequest + ` differs from the graph`},
		{"a part with nothing in it in the graph", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('interaction', '` + factsRequest + `', 'frame', 'value', '{}', '` + factsAskedAt + `', '{}', 0)`, `part without a number of short answer ` + factsRequest + ` differs from the graph`},
		{"a queued run without a node", `delete from graph_nodes` + run, `queued run ` + factsRun + ` has no node`},
		{"another person, time and conversation of a run", `update going_runs set author_login = 'bob@example.com', created_at = now(), conversation_id = '` + factsOther + `'` + run,
			`queued run ` + factsRun + ` differs from the graph: author_login, created_at, conversation_id`},
		{"two rows", `delete from graph_nodes where kind = 'interaction'`, `queued run ` + factsRun + ` has no node; short answer ` + factsRequest + ` has no node`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := migrating.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), test.write); err != nil {
				t.Fatalf("change one side: %v", err)
			}
			_, err = tx.Exec(t.Context(), string(comparison))
			requireCompared(t, err, test.want)
		})
	}
}

func requireCompared(t *testing.T, err error, stopsAt string) {
	t.Helper()
	if stopsAt == "" {
		if err != nil {
			t.Fatalf("the comparison stopped: %v", err)
		}
		return
	}
	if want := "command_bar_follows_graph: " + stopsAt + " (SQLSTATE"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the comparison answered %v, want it to stop and list %q alone", err, stopsAt)
	}
}

func TestOneSourceFactsMigrateAStoredCommandBar(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, commandBarFollowsGraph)
	for _, test := range []struct{ name, write, want string }{
		{"every row equal to the graph", `select 1`, ``},
		{"two rows", `delete from graph_nodes where kind = 'interaction'`, `queued run ` + factsRun + ` has no node; short answer ` + factsRequest + ` has no node`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			seedCommandBar(t, database)
			execFixture(t, t.Context(), database, "change one side", test.write)
			if err := database.migrate(t.Context(), migrationsThrough(t, commandBarFollowsGraph)); err != nil {
				t.Fatalf("the guards were refused: %v", err)
			}
			if err := commitOf(t.Context(), database, factsOlderServerWrites+runNodeSQL(factsNewRun, factsNewRun)); err != nil {
				t.Fatalf("the older server's write beside the guards was refused: %v", err)
			}
			stored := commandBarOf(t, database)
			err := database.migrate(t.Context(), migrationsThrough(t, commandBarCompared))
			if after := commandBarOf(t, database); after != stored {
				t.Errorf("the comparison left\n%s\nwant\n%s", after, stored)
			}
			requireCompared(t, err, test.want)
		})
	}
}

func TestOneSourceFactsAreComparedBesideWrites(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, commandBarFollowsGraph))
	seedCommandBar(t, database)
	if err := database.migrate(t.Context(), migrationsThrough(t, commandBarFollowsGraph)); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	var backend int32
	if err := holder.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `lock table going_events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	compared := make(chan error, 1)
	go func() {
		compared <- database.migrate(context.WithoutCancel(t.Context()), migrationsThrough(t, commandBarCompared))
	}()
	testwait.Until(t, "the comparison to wait for going_events", func() (struct{}, bool) {
		select {
		case err := <-compared:
			t.Fatalf("the comparison ended while going_events was held: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, backend).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, waiting
	})
	var held []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(distinct lock.relation::regclass || ' ' || lock.mode), '{}')
		from pg_locks lock join pg_class class on class.oid = lock.relation
		where $1 = any(pg_blocking_pids(lock.pid)) and lock.granted and class.relkind in ('r', 'v')
		  and class.relnamespace = 'public'::regnamespace and lock.mode <> 'AccessShareLock'`, backend).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 {
		t.Errorf("the comparison holds %q, want the locks of a read alone", held)
	}
	var written, waiting bool
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local lock_timeout = '1s';`+factsOlderServerWrites+runNodeSQL(factsNewRun, factsNewRun)); err != nil {
			return err
		}
		written = true
		return tx.QueryRow(t.Context(), `select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, backend).Scan(&waiting)
	}); err != nil {
		t.Fatalf("a write beside the comparison (written %t): %v", written, err)
	}
	if !waiting {
		t.Error("the comparison no longer waited when the write was made, so this shows nothing")
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-compared; err != nil {
		t.Fatalf("the comparison beside a write: %v", err)
	}
}
