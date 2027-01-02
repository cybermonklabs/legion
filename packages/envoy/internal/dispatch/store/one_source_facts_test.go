package store

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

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

const (
	factsDocument        = "70000000-0000-4000-8000-00000000000a"
	factsOtherDocument   = "70000000-0000-4000-8000-00000000000b"
	factsMovedDocument   = "70000000-0000-4000-8000-00000000000c"
	factsComment         = "80000000-0000-4000-8000-000000000001"
	factsDocumentComment = "80000000-0000-4000-8000-000000000002"
	factsDirectPost      = "80000000-0000-4000-8000-000000000003"
	factsNewComment      = "80000000-0000-4000-8000-000000000004"
	factsAsk             = "90000000-0000-4000-8000-000000000001"
	factsBlockAsk        = "90000000-0000-4000-8000-000000000002"
	factsNewAsk          = "90000000-0000-4000-8000-000000000003"
	factsQuotingBlockAsk = "90000000-0000-4000-8000-000000000004"
	factsCommentGuard    = "comments_follow_graph"
	factsAskGuard        = "asks_follow_graph"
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

func itemNodeSQL(kind, id string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('` + kind + `', '` + id + `', '` + kind + `', 'project', 'live', '` + factsAskedAt + `', '` + factsAsker + `', 0, 'BAR');`
}

func documentFactSQL(kind, id, relation, address string, asserted bool) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
		('` + kind + `', '` + id + `', '` + relation + `', 'artifact', '` + address + `', '` + factsAskedAt + `', '{}', 0, ` + strconv.FormatBool(asserted) + `);`
}

func statedDocumentSQL(kind, id, relation string) string {
	return documentFactSQL(kind, id, relation, "BAR-1/a", false) + documentFactSQL(kind, id, relation, "BAR-1/a", true)
}

const (
	authorAndTimeGiven  = `'` + factsAsker + `', '` + factsAskedAt + `'`
	authorAndTimeFilled = `null, null`
)

func commentRowSQL(id, authorAndTime string) string {
	return `insert into comments (id, node_kind, node_address, artifact_id, body, author, created_at) values ('` + id + `', 'comment', '` + id + `', '` + factsDocument + `', 'b', ` + authorAndTime + `);`
}

func askRowSQL(id, authorAndTime string) string {
	return `insert into asks (id, node_kind, node_address, artifact_id, question, author, created_at) values ('` + id + `', 'ask', '` + id + `', '` + factsDocument + `', 'q', ` + authorAndTime + `);`
}

func withoutLink(kind, id, row string) string {
	return strings.Replace(row, `'`+kind+`', '`+id+`'`, `null, null`, 1)
}

func dropNodeKeySQL(kind string) string {
	return `alter table ` + kind + `s drop constraint ` + kind + `s_node;`
}

func linkItemSQL(kind, id string) string {
	return `update ` + kind + `s set node_kind = '` + kind + `', node_address = '` + id + `' where id = '` + id + `';`
}

const (
	movedDocumentRowSQL  = `insert into artifacts (id, issue_key, project_key, slug, name, kind, ref_key, created_by) values ('` + factsMovedDocument + `', 'BAR-1', 'BAR', 'c', 'c.md', 'doc', 'BAR-1/c', '{}');`
	moveDocumentSQL      = `update artifacts set slug = 'moved' where id = '` + factsMovedDocument + `';`
	renumberDocumentSQL  = `update artifacts set id = '70000000-0000-4000-8000-00000000000d' where id = '` + factsMovedDocument + `';`
	newQuotingCommentSQL = `insert into comments (id, node_kind, node_address, issue_key, body, anchor, author, created_at) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', 'b', '{"artifact_id":"` + factsMovedDocument + `"}', ` + authorAndTimeGiven + `);`
)

func quotingCommentSQL() string {
	return itemNodeSQL("comment", factsNewComment) + documentFactSQL("comment", factsNewComment, "anchored_to", "BAR-1/c", true) + newQuotingCommentSQL
}

func seedItems(t *testing.T, database *Store) {
	t.Helper()
	const quote = `{"artifact_id":"{70000000-0000-4000-8000-00000000000A}","quote":"q"}`
	execFixture(t, t.Context(), database, "seed comments and questions", `
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('BAR-1', 'BAR', 1, 't', 'todo', '{}', 'a0');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, ref_key, created_by) values
			('`+factsDocument+`', 'BAR-1', 'BAR', 'a', 'a.md', 'doc', 'BAR-1/a', '{}'),
			('`+factsOtherDocument+`', 'BAR-1', 'BAR', 'b', 'b.md', 'doc', 'BAR-1/b', '{}');`+
		itemNodeSQL("comment", factsComment)+statedDocumentSQL("comment", factsComment, "anchored_to")+`
		insert into comments (id, node_kind, node_address, issue_key, body, anchor, author, created_at) values ('`+factsComment+`', 'comment', '`+factsComment+`', 'BAR-1', 'b', '`+quote+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("comment", factsDocumentComment)+statedDocumentSQL("comment", factsDocumentComment, "owned_by")+commentRowSQL(factsDocumentComment, authorAndTimeGiven)+
		itemNodeSQL("comment", factsDirectPost)+documentFactSQL("comment", factsDirectPost, "mentions", "BAR-1/a", true)+`
		insert into comments (id, node_kind, node_address, direct_session_id, body, author, created_at) values ('`+factsDirectPost+`', 'comment', '`+factsDirectPost+`', 's1', 'b', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsAsk)+statedDocumentSQL("ask", factsAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, issue_key, question, anchor, author, created_at) values ('`+factsAsk+`', 'ask', '`+factsAsk+`', 'BAR-1', 'q', '`+quote+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsBlockAsk)+statedDocumentSQL("ask", factsBlockAsk, "owned_by")+statedDocumentSQL("ask", factsBlockAsk, "part_of")+
		statedDocumentSQL("ask", factsBlockAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, artifact_id, question, block_id, block_artifact_id, author, created_at) values
			('`+factsBlockAsk+`', 'ask', '`+factsBlockAsk+`', '`+factsDocument+`', 'q', 'q1', '`+factsDocument+`', `+authorAndTimeGiven+`);`+
		itemNodeSQL("ask", factsQuotingBlockAsk)+documentFactSQL("ask", factsQuotingBlockAsk, "part_of", "BAR-1/b", true)+statedDocumentSQL("ask", factsQuotingBlockAsk, "anchored_to")+`
		insert into asks (id, node_kind, node_address, issue_key, question, block_id, block_artifact_id, anchor, author, created_at) values
			('`+factsQuotingBlockAsk+`', 'ask', '`+factsQuotingBlockAsk+`', 'BAR-1', 'q', 'q2', '`+factsOtherDocument+`', '`+quote+`', `+authorAndTimeGiven+`)`)
}

func itemsOf(t *testing.T, database *Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(E'\n',
		(select string_agg(to_jsonb(c)::text, E'\n' order by c.id) from comments c),
		(select string_agg(to_jsonb(a)::text, E'\n' order by a.id) from asks a),
		(select string_agg(to_jsonb(n)::text, E'\n' order by n.kind, n.id) from graph_nodes n where n.kind in ('ask', 'comment')),
		(select string_agg(to_jsonb(f)::text, E'\n' order by f.seq) from graph_tuples f where f.from_kind in ('ask', 'comment')))`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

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
	state := ReadSQLState(err)
	refused := state.PgError()
	if !state.Is(pgerrcode.CheckViolation) || refused.ConstraintName != constraint {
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

func TestOneSourceFactsRefuseAnItemWhereOneSideChangesAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	comment, ask := ` where id = '`+factsComment+`'`, ` where id = '`+factsAsk+`'`
	elsewhere := `anchor = jsonb_set(anchor, '{artifact_id}', '"` + factsOtherDocument + `"')`
	type refusal struct{ name, write, constraint, id string }
	refusals := []refusal{
		{"a comment without a node", `insert into comments (id, issue_key, author, body) values ('` + factsNewComment + `', 'BAR-1', '{}', 'b')`, factsCommentGuard, factsNewComment},
		{"a new comment of another author", itemNodeSQL("comment", factsNewComment) + `insert into comments (id, node_kind, node_address, issue_key, author, body, created_at) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', '{}', 'b', null)`, factsCommentGuard, factsNewComment},
		{"a new comment that names no time", itemNodeSQL("comment", factsNewComment) + `insert into comments (id, node_kind, node_address, issue_key, body) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 'BAR-1', 'b')`, factsCommentGuard, factsNewComment},
		{"a new comment on a document that the graph lacks", itemNodeSQL("comment", factsNewComment) + commentRowSQL(factsNewComment, authorAndTimeFilled), factsCommentGuard, factsNewComment},
		{"the author of a comment", `update comments set author = '{}'` + comment, factsCommentGuard, factsComment},
		{"the time of a comment", `update comments set created_at = created_at + interval '1 microsecond'` + comment, factsCommentGuard, factsComment},
		{"the document of a comment", `update comments set artifact_id = '` + factsOtherDocument + `' where id = '` + factsDocumentComment + `'`, factsCommentGuard, factsDocumentComment},
		{"the document that a comment quotes", `update comments set ` + elsewhere + comment, factsCommentGuard, factsComment},
		{"a comment that quotes nothing any more", `update comments set anchor = null` + comment, factsCommentGuard, factsComment},
		{"the id of a comment", `delete from comment_block_state; update comments set id = '` + factsNewComment + `'` + comment, factsCommentGuard, factsNewComment},
		{"a question without a node", `insert into asks (id, issue_key, author, question) values ('` + factsNewAsk + `', 'BAR-1', '{}', 'q')`, factsAskGuard, factsNewAsk},
		{"a new question of another author", itemNodeSQL("ask", factsNewAsk) + `insert into asks (id, node_kind, node_address, issue_key, author, question, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', '{}', 'q', null)`, factsAskGuard, factsNewAsk},
		{"a new question that names no time", itemNodeSQL("ask", factsNewAsk) + `insert into asks (id, node_kind, node_address, issue_key, question) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q')`, factsAskGuard, factsNewAsk},
		{"a new question on a document that the graph lacks", itemNodeSQL("ask", factsNewAsk) + askRowSQL(factsNewAsk, authorAndTimeFilled), factsAskGuard, factsNewAsk},
		{"the author of a question", `update asks set author = '{}'` + ask, factsAskGuard, factsAsk},
		{"the time of a question", `update asks set created_at = created_at + interval '1 microsecond'` + ask, factsAskGuard, factsAsk},
		{"the document of a question", `update asks set artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `'`, factsAskGuard, factsBlockAsk},
		{"the document of a question's block", `update asks set block_artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `'`, factsAskGuard, factsBlockAsk},
		{"the document that a question quotes", `update asks set ` + elsewhere + ask, factsAskGuard, factsAsk},
		{"the document that a question in a block quotes", `update asks set ` + elsewhere + ` where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"a word for the document that a question in a block quotes", `update asks set anchor = jsonb_set(anchor, '{artifact_id}', '"word"') where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"the block of a question that quotes another document", `update asks set block_artifact_id = '` + factsDocument + `' where id = '` + factsQuotingBlockAsk + `'`, factsAskGuard, factsQuotingBlockAsk},
		{"the id of a question", `delete from ask_block_state; update asks set id = '` + factsNewAsk + `'` + ask, factsAskGuard, factsNewAsk},
		{"a document for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/a", true), factsCommentGuard, factsDirectPost},
		{"two documents for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/a", true) + documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/b", true), factsCommentGuard, factsDirectPost},
		{"a second document, of a lower id, for the block of a question", documentFactSQL("ask", factsQuotingBlockAsk, "part_of", "BAR-1/a", true), factsAskGuard, factsQuotingBlockAsk},
		{"an address without a document for a post that has none", documentFactSQL("comment", factsDirectPost, "owned_by", "BAR-1/gone", true), factsCommentGuard, factsDirectPost},
		{"a mention that becomes the document of a post", `update graph_tuples set kind = 'owned_by' where from_id = '` + factsDirectPost + `'`, factsCommentGuard, factsDirectPost},
	}
	for _, item := range []struct{ name, kind, id, another, newRow, newID, constraint string }{
		{"a comment", "comment", factsDirectPost, factsComment, commentRowSQL(factsNewComment, authorAndTimeGiven), factsNewComment, factsCommentGuard},
		{"a question", "ask", factsAsk, factsBlockAsk, askRowSQL(factsNewAsk, authorAndTimeGiven), factsNewAsk, factsAskGuard},
	} {
		node := ` where kind = '` + item.kind + `' and id = '` + item.id + `'`
		row := ` where id = '` + item.id + `'`
		refusals = append(refusals,
			refusal{"no node named by " + item.name, `update ` + item.kind + `s set node_kind = null, node_address = null` + row, item.constraint, item.id + " differs from the graph: node_kind, node_address"},
			refusal{"the node of another item named by " + item.name, `update ` + item.kind + `s set node_address = '` + item.another + `'` + row, item.constraint, item.id + " differs from the graph: node_address"},
			refusal{"a node of another kind named by " + item.name, `update ` + item.kind + `s set node_kind = 'interaction', node_address = '` + factsRun + `'` + row, item.constraint, item.id + " differs from the graph: node_kind, node_address"},
			refusal{"no node named by " + item.name + " that is new", itemNodeSQL(item.kind, item.newID) + documentFactSQL(item.kind, item.newID, "owned_by", "BAR-1/a", true) + withoutLink(item.kind, item.newID, item.newRow),
				item.constraint, item.newID + " differs from the graph: node_kind, node_address"},
			refusal{"the author on the node of " + item.name, `update graph_nodes set made_by = '{}'` + node, item.constraint, item.id},
			refusal{"the time on the node of " + item.name, `update graph_nodes set made_at = made_at + interval '1 microsecond'` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " removed", dropNodeKeySQL(item.kind) + `delete from graph_nodes` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " under another id", dropNodeKeySQL(item.kind) + `update graph_nodes set id = '` + factsOther + `'` + node, item.constraint, item.id},
			refusal{"the node of " + item.name + " under another kind", dropNodeKeySQL(item.kind) + `update graph_nodes set kind = 'x'` + node, item.constraint, item.id})
	}
	for _, document := range []struct{ name, kind, id, relation, constraint string }{
		{"the document of a comment", "comment", factsDocumentComment, "owned_by", factsCommentGuard},
		{"the document that a comment quotes", "comment", factsComment, "anchored_to", factsCommentGuard},
		{"the document of a question", "ask", factsBlockAsk, "owned_by", factsAskGuard},
		{"the document of a question's block", "ask", factsBlockAsk, "part_of", factsAskGuard},
		{"the document that a question quotes", "ask", factsAsk, "anchored_to", factsAskGuard},
		{"the document that a question in a block quotes", "ask", factsQuotingBlockAsk, "anchored_to", factsAskGuard},
	} {
		facts := ` where from_kind = '` + document.kind + `' and from_id = '` + document.id + `' and kind = '` + document.relation + `' and to_kind = 'artifact'`
		for _, change := range []struct{ name, write string }{
			{"a second one", documentFactSQL(document.kind, document.id, document.relation, "BAR-1/b", true)},
			{"another one", `update graph_tuples set to_id = 'BAR-1/b'` + facts + ` and asserted`},
			{"ended by a newer fact", documentFactSQL(document.kind, document.id, document.relation, "BAR-1/a", false)},
			{"ended by an older fact that becomes the newest", `update graph_tuples set seq = nextval('graph_tuples_seq_seq')` + facts + ` and not asserted`},
			{"ended in place", `update graph_tuples set asserted = false` + facts},
			{"given to another item", `update graph_tuples set from_id = '` + factsOther + `'` + facts},
			{"given to another kind of item", `update graph_tuples set from_kind = 'x'` + facts},
			{"under another relation", `update graph_tuples set kind = 'mentions'` + facts},
			{"as another kind of thing", `update graph_tuples set to_kind = 'issue'` + facts},
			{"removed", `delete from graph_tuples` + facts},
		} {
			refusals = append(refusals, refusal{document.name + ", " + change.name, change.write, document.constraint, document.id})
		}
	}
	for _, item := range []struct{ name, kind, id, relation, row, constraint string }{
		{"that a comment quotes", "comment", factsNewComment, "anchored_to", newQuotingCommentSQL, factsCommentGuard},
		{"of a comment", "comment", factsNewComment, "owned_by", strings.Replace(commentRowSQL(factsNewComment, authorAndTimeGiven), factsDocument, factsMovedDocument, 1), factsCommentGuard},
		{"that a question quotes", "ask", factsNewAsk, "anchored_to", `insert into asks (id, node_kind, node_address, issue_key, question, anchor, author, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q', '{"artifact_id":"` + factsMovedDocument + `"}', ` + authorAndTimeGiven + `);`, factsAskGuard},
		{"of a question", "ask", factsNewAsk, "owned_by", strings.Replace(askRowSQL(factsNewAsk, authorAndTimeGiven), factsDocument, factsMovedDocument, 1), factsAskGuard},
		{"of a question's block", "ask", factsNewAsk, "part_of", `insert into asks (id, node_kind, node_address, issue_key, question, block_id, block_artifact_id, author, created_at) values ('` + factsNewAsk + `', 'ask', '` + factsNewAsk + `', 'BAR-1', 'q', 'q9', '` + factsMovedDocument + `', ` + authorAndTimeGiven + `);`, factsAskGuard},
	} {
		stored := movedDocumentRowSQL + itemNodeSQL(item.kind, item.id) + documentFactSQL(item.kind, item.id, item.relation, "BAR-1/c", true) + item.row + `set constraints all immediate; set constraints all deferred;`
		refusals = append(refusals, refusal{"another address of the document " + item.name, stored + moveDocumentSQL, item.constraint, item.id})
		if item.relation == "anchored_to" {
			refusals = append(refusals, refusal{"another id of the document " + item.name, stored + renumberDocumentSQL, item.constraint, item.id})
			refusals = append(refusals, refusal{"the document " + item.name + " removed", stored + `delete from artifacts where id = '` + factsMovedDocument + `'`, item.constraint, item.id})
		}
	}
	const noDocument = "00000000-0000-0000-0000-000000000000"
	refusals = append(refusals, refusal{"a document at an address that a comment names without one", movedDocumentRowSQL + itemNodeSQL("comment", factsNewComment) +
		documentFactSQL("comment", factsNewComment, "anchored_to", "BAR-1/moved", true) + strings.Replace(newQuotingCommentSQL, factsMovedDocument, noDocument, 1) +
		`set constraints all immediate; set constraints all deferred;` + moveDocumentSQL, factsCommentGuard, factsNewComment})
	endsQuote := documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false)
	for _, quoted := range []struct{ name, write string }{
		{"another document", endsQuote + documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true)},
		{"a second document", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true)},
		{"an address without a document", endsQuote + documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/gone", true)},
	} {
		refusals = append(refusals, refusal{quoted.name + " that a question in a block quotes in the graph alone", quoted.write, factsAskGuard, factsBlockAsk})
	}
	for _, test := range refusals {
		t.Run(test.name, func(t *testing.T) {
			before := itemsOf(t, database)
			requireGuardRefused(t, commitOf(t.Context(), database, test.write), test.constraint, test.id)
			if after := itemsOf(t, database); after != before {
				t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestOneSourceFactsPassWhereBothSidesAgree(t *testing.T) {
	t.Parallel()
	type agreement struct{ name, write, read, want string }
	agreements := []agreement{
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
		{"a post of a direct conversation that says no author and no time gets both from its node",
			itemNodeSQL("comment", factsNewComment) + `insert into comments (id, node_kind, node_address, direct_session_id, body, author, created_at) values ('` + factsNewComment + `', 'comment', '` + factsNewComment + `', 's1', 'b', null, null)`,
			`select concat_ws(' ', author ->> 'id', created_at = '` + factsAskedAt + `') from comments where id = '` + factsNewComment + `'`, `s1 t`},
		{"a question's block moved to another document with its facts",
			`update asks set block_artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `';` +
				documentFactSQL("ask", factsBlockAsk, "part_of", "BAR-1/a", false) + documentFactSQL("ask", factsBlockAsk, "part_of", "BAR-1/b", true) +
				documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false) + documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true),
			`select block_artifact_id::text from asks where id = '` + factsBlockAsk + `'`, factsOtherDocument},
		{"a question in a block that quotes nothing in the graph either",
			documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false),
			`select count(*)::text from asks where anchor is null`, `1`},
		{"another address of a document that no item names", movedDocumentRowSQL + moveDocumentSQL,
			`select ref_key from artifacts where id = '` + factsMovedDocument + `'`, `BAR-1/moved`},
		{"another address of a document with the facts of its items",
			`update artifacts set slug = 'moved' where id = '` + factsDocument + `'; update graph_tuples set to_id = 'BAR-1/moved' where to_kind = 'artifact' and to_id = 'BAR-1/a'`,
			`select ref_key from artifacts where id = '` + factsDocument + `'`, `BAR-1/moved`},
		{"another id of a document that no item names", movedDocumentRowSQL + renumberDocumentSQL,
			`select ref_key from artifacts where id = '70000000-0000-4000-8000-00000000000d'`, `BAR-1/c`},
		{"a document removed that no item names", movedDocumentRowSQL + `delete from artifacts where id = '` + factsMovedDocument + `'`,
			`select count(*)::text from artifacts`, `2`},
		{"the anchors of a comment and of a question in the usual spelling",
			`update comments set anchor = jsonb_set(anchor, '{artifact_id}', '"` + factsDocument + `"') where id = '` + factsComment + `';
			update asks set anchor = jsonb_set(anchor, '{artifact_id}', '"` + factsDocument + `"') where id = '` + factsAsk + `'`,
			`select (c.anchor = a.anchor)::text from comments c, asks a where c.id = '` + factsComment + `' and a.id = '` + factsAsk + `'`, `true`},
		{"comments and questions removed with their nodes",
			`delete from asks; delete from comments; delete from graph_nodes where kind in ('ask', 'comment'); delete from graph_tuples where from_kind in ('ask', 'comment')`,
			`select count(*)::text from (select id from asks union all select id from comments) left_over`, `0`},
		{"comments and questions removed with their nodes while the facts stay",
			`delete from asks; delete from comments; delete from graph_nodes where kind in ('ask', 'comment')`,
			`select (count(*) > 0)::text from graph_tuples where from_kind in ('ask', 'comment')`, `true`},
		{"the documents of items that have neither a row nor a node, one of them under a word for its id",
			documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/a", true) + documentFactSQL("ask", factsNewAsk, "part_of", "BAR-1/a", true) + documentFactSQL("comment", "word", "owned_by", "BAR-1/a", true),
			`select count(*)::text from graph_tuples where from_id in ('` + factsNewComment + `', '` + factsNewAsk + `', 'word')`, `3`},
	}
	for _, item := range []struct {
		name, kind, table, id, stored string
		row                           func(id, authorAndTime string) string
	}{
		{"a comment", "comment", "comments", factsNewComment, factsComment, commentRowSQL}, {"a question", "ask", "asks", factsNewAsk, factsAsk, askRowSQL},
	} {
		graph := itemNodeSQL(item.kind, item.id) + documentFactSQL(item.kind, item.id, "owned_by", "BAR-1/a", true)
		read := `select concat_ws(' ', author ->> 'id', created_at = '` + factsAskedAt + `') from ` + item.table + ` where id = '`
		for _, row := range []struct{ name, authorAndTime string }{
			{" that says no author and no time gets both from its node", authorAndTimeFilled},
			{" that says no time gets it from its node", `'` + factsAsker + `', null`},
			{" that says no author gets it from its node", `null, '` + factsAskedAt + `'`},
		} {
			agreements = append(agreements, agreement{item.name + row.name, graph + item.row(item.id, row.authorAndTime), read + item.id + `'`, `s1 t`})
		}
		agreements = append(agreements,
			agreement{item.name + " before its node, its fact and the link to both", withoutLink(item.kind, item.id, item.row(item.id, authorAndTimeGiven)) + graph + linkItemSQL(item.kind, item.id), read + item.id + `'`, `s1 t`},
			agreement{"the author and the time of " + item.name + " and of its node changed together",
				`update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}', made_at = '2026-12-02T10:00:00Z' where id = '` + item.stored + `';
				update ` + item.table + ` set author = '{"kind":"user","id":"bob@example.com"}', created_at = '2026-12-02T10:00:00Z' where id = '` + item.stored + `'`,
				read + item.stored + `'`, `bob@example.com f`})
	}
	for _, test := range agreements {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			seedItems(t, database)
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

// TestAShortAnswerWithoutWordsGetsTheSameRowKeys compares the row that a server of the release before
// writes with the row of this release, which repeats neither the words nor the times. Its control
// makes one key from the words.
func TestAShortAnswerWithoutWordsGetsTheSameRowKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	differs := func(id string) string {
		t.Helper()
		execFixture(t, t.Context(), database, "store an answer without words", requestNodeSQL(id)+`insert into going_requests (id) values ('`+id+`');`)
		var columns string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(held.key, ' ' order by held.key), '')
			from going_requests told, going_requests bare, jsonb_each(to_jsonb(told)) held
			where told.id = $1 and bare.id = $2 and told.project_key = 'BAR' and held.value is distinct from to_jsonb(bare) -> held.key
			  and held.key not in ('id', 'words', 'created_at', 'ends_at', 'card_person')`, factsRequest, id).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		return columns
	}
	if got := differs(factsNewRequest); got != "" {
		t.Errorf("the row without words differs from the row with words in %q, want the same keys", got)
	}
	execFixture(t, t.Context(), database, "make a key from the words", `
		create function key_from_words() returns trigger language plpgsql as $$ begin new.owner := coalesce(new.words, 'nobody'); return new; end $$;
		create trigger zzz_key_from_words before insert on going_requests for each row execute function key_from_words();`)
	if got := differs(factsOther); got != "owner" {
		t.Errorf("with an owner that is made from the words, the row without words differs in %q, want owner", got)
	}
}

func TestOneSourceFactsStartNoFunctionForAnotherItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	const started = "a guard started"
	starts := func(t *testing.T, statements string) bool {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		for _, guard := range []string{"graph_nodes_interaction_guard", "graph_tuples_interaction_guard", "graph_nodes_item_guard", "graph_tuples_item_guard", "artifacts_item_guard", "comments_guard", "asks_guard"} {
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
		{"a mention of a comment, of a question and in each", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('comment', '` + factsComment + `', 'mentions', 'ask', '` + strings.ToUpper(factsAsk) + `', now(), '{}', 0),
			('ask', '` + factsAsk + `', 'mentions', 'comment', '` + strings.ToUpper(factsComment) + `', now(), '{}', 0),
			('comment', '` + factsNewComment + `', 'mentions', 'artifact', 'BAR-1/a', now(), '{}', 0);
			update graph_tuples set to_id = 'BAR-1/b' where kind = 'mentions' and to_kind = 'artifact'; delete from graph_tuples where kind = 'mentions'`, false},
		{"the place of a comment and of a question in the conversation of their issue", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('comment', '` + factsComment + `', 'part_of', 'issue', 'BAR-1', now(), '{}', 0), ('ask', '` + factsAsk + `', 'part_of', 'comment', '` + factsComment + `', now(), '{}', 0)`, false},
		{"the quote of a comment and of a question", `update comments set anchor = anchor || '{"quote":"z","orphaned":true}'; update asks set anchor = anchor || '{"quote":"z","orphaned":true}'`, false},
		{"the words of a comment and of a question", `update comments set body = 'z', edited_at = now(); update asks set question = 'z', edited_at = now()`, false},
		{"the protection keys of comments, questions, their nodes and their facts", `update comments set project_key = 'ELSE'; update asks set project_key = 'ELSE';
			update graph_nodes set project_key = 'ELSE', owner = 'person:alice@example.com', parties = '{person:alice@example.com}' where kind in ('ask', 'comment');
			update graph_tuples set project_key = 'ELSE', owner = 'person:alice@example.com' where from_kind in ('ask', 'comment')`, false},
		{"the state of a comment's and a question's node", `update graph_nodes set state = 'gone', attributes = '{"x":1}' where kind in ('ask', 'comment')`, false},
		{"a save of a document", `update artifacts set name = 'z', last_seq = last_seq + 1, project_key = project_key, slug = slug`, false},
		{"another address of a document", `update artifacts set slug = 'moved' where id = '` + factsDocument + `'`, true},
		{"another id of a document", movedDocumentRowSQL + renumberDocumentSQL, true},
		{"a removed document", movedDocumentRowSQL + `delete from artifacts where id = '` + factsMovedDocument + `'`, true},
		{"the author of a comment", `update comments set author = '{}'`, true},
		{"the time of a question", `update asks set created_at = now()`, true},
		{"the document of a question", documentFactSQL("ask", factsAsk, "owned_by", "BAR-1/a", true), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := starts(t, test.write); got != test.starts {
				t.Errorf("the write starts a guard: %t, want %t", got, test.starts)
			}
		})
	}
}

// TestOneSourceFactsReadTheFactsOfOneItemAlone holds the guard to the index by the item. By the index
// of a document's facts, each new comment on a document would read the facts of all the others.
func TestOneSourceFactsReadTheFactsOfOneItemAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	const comments, readForEach = 200, 20
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), `
		with item as materialized (select md5('read-' || n)::uuid as id from generate_series(1, `+strconv.Itoa(comments)+`) n),
		made as (insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'comment', id::text, 'comment', 'project', 'live', now(), '`+factsAsker+`', 0 from item),
		stated as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'comment', id::text, 'owned_by', 'artifact', 'BAR-1/a', now(), '{}', 0 from item)
		insert into comments (id, node_kind, node_address, artifact_id, author, created_at, body) select id, 'comment', id::text, '`+factsDocument+`', '`+factsAsker+`', now(), 'b' from item`); err != nil {
		t.Fatal(err)
	}
	factsRead := func() (read int64) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select seq_tup_read + idx_tup_fetch from pg_stat_xact_user_tables where relid = 'graph_tuples'::regclass`).Scan(&read); err != nil {
			t.Fatal(err)
		}
		return read
	}
	before := factsRead()
	if _, err := tx.Exec(t.Context(), `set constraints item_guard_insert immediate`); err != nil {
		t.Fatal(err)
	}
	if read := factsRead() - before; read == 0 || read > comments*readForEach {
		t.Errorf("the guard read %d facts for %d new comments on one document, want at least one and at most %d for each", read, comments, readForEach)
	}
}

// TestOneSourceFactsHoldWhereADocumentChangesBesideANewComment has a comment that only quotes the
// document: one that belongs to it already locks its row by the foreign key.
func TestOneSourceFactsHoldWhereADocumentChangesBesideANewComment(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, write string }{
		{"another address", moveDocumentSQL}, {"the document removed", `delete from artifacts where id = '` + factsMovedDocument + `';`},
	} {
		for _, order := range []struct {
			name   string
			writes [2]string
		}{
			{"the comment is judged first", [2]string{quotingCommentSQL(), change.write}},
			{"the document is judged first", [2]string{change.write, quotingCommentSQL()}},
		} {
			t.Run(change.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a document that no item names", movedDocumentRowSQL)
				ctx := context.WithoutCancel(t.Context())
				writers := [2]*factsWriter{openFactsWriter(t, database, `select 1`), openFactsWriter(t, database, `select 1`)}
				for i, writer := range writers {
					writer.untilItEndsOrWaits(t, database, func() error {
						_, err := writer.tx.Exec(ctx, order.writes[i]+`set constraints all immediate`)
						return err
					})
				}
				for _, writer := range writers {
					<-writer.ended
					if writer.err == nil {
						writer.err = writer.tx.Commit(ctx)
					}
				}
				if writers[0].err != nil {
					t.Fatalf("the first writer answered %v, want it to commit", writers[0].err)
				}
				requireGuardRefused(t, writers[1].err, factsCommentGuard, factsNewComment)
			})
		}
	}
}

// TestOneSourceFactsLetAnOldDocumentChangeBesideASaveOfItsItem has an item that quoted the document once and
// quotes another one now. Of the document's writer and the item's, each has written before either is judged.
func TestOneSourceFactsLetAnOldDocumentChangeBesideASaveOfItsItem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, kind, id, change string }{
		{"a comment, the document removed", "comment", factsComment, `delete from artifacts where id = '` + factsMovedDocument + `';`},
		{"a question, another address", "ask", factsAsk, moveDocumentSQL},
	} {
		quotes := func(address string, asserted bool) string {
			return documentFactSQL(test.kind, test.id, "anchored_to", address, asserted)
		}
		for _, order := range []struct {
			name   string
			writes [2]string
		}{
			{"the item is judged first", [2]string{quotes("BAR-1/a", true), test.change}},
			{"the document is judged first", [2]string{test.change, quotes("BAR-1/a", true)}},
		} {
			t.Run(test.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a document that the item quoted once", movedDocumentRowSQL+quotes("BAR-1/c", true)+quotes("BAR-1/c", false))
				ctx := context.WithoutCancel(t.Context())
				writers := [2]*factsWriter{openFactsWriter(t, database, order.writes[0]), openFactsWriter(t, database, order.writes[1])}
				for i, writer := range writers {
					writer.untilItEndsOrWaits(t, database, func() error {
						_, err := writer.tx.Exec(ctx, `set constraints all immediate`)
						return err
					})
					select {
					case <-writer.ended:
					default:
						t.Errorf("writer %d waits for the other one, want no wait", i+1)
					}
				}
				for i, writer := range writers {
					<-writer.ended
					if writer.err == nil {
						writer.err = writer.tx.Commit(ctx)
					}
					if writer.err != nil {
						t.Errorf("writer %d answered %v, want it to commit", i+1, writer.err)
					}
				}
			})
		}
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

func TestOneSourceFactsLetTheSecondWriterOfAnItemSeeTheFirst(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, kind, id  string
		relations       []string
		row, constraint string
	}{
		{"a comment", "comment", factsDocumentComment, []string{"owned_by"}, `update comments set artifact_id`, factsCommentGuard},
		{"a question", "ask", factsBlockAsk, []string{"part_of", "anchored_to"}, `update asks set block_artifact_id`, factsAskGuard},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			seedItems(t, database)
			var moved string
			for _, relation := range test.relations {
				moved += documentFactSQL(test.kind, test.id, relation, "BAR-1/a", false) + documentFactSQL(test.kind, test.id, relation, "BAR-1/b", true)
			}
			first := openFactsWriter(t, database, moved+test.row+` = '`+factsOtherDocument+`' where id = '`+test.id+`'; set constraints all immediate`)
			second := openFactsWriter(t, database, documentFactSQL(test.kind, test.id, test.relations[0], "BAR-1/a", true))
			second.untilItEndsOrWaits(t, database, func() error { return second.tx.Commit(context.WithoutCancel(t.Context())) })
			if err := first.tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			<-second.ended
			requireGuardRefused(t, second.err, test.constraint, test.id)
		})
	}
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

func (writer *factsWriter) execAndCommit(ctx context.Context, statements string) error {
	if _, err := writer.tx.Exec(ctx, statements); err != nil {
		return err
	}
	return writer.tx.Commit(ctx)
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
	newComment := itemNodeSQL("comment", factsNewComment) + documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/a", true)
	newAsk := itemNodeSQL("ask", factsNewAsk) + documentFactSQL("ask", factsNewAsk, "owned_by", "BAR-1/a", true)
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
		{"the author on the node of a comment", newComment, commentRowSQL(factsNewComment, authorAndTimeFilled), `update graph_nodes set made_by = '{}' where id = '` + factsNewComment + `'`, factsCommentGuard, factsNewComment},
		{"the time on the node of a question", newAsk, askRowSQL(factsNewAsk, authorAndTimeFilled), `update graph_nodes set made_at = now() where id = '` + factsNewAsk + `'`, factsAskGuard, factsNewAsk},
		{"the author on the node that a comment moves to", itemNodeSQL("comment", factsNewComment), `delete from comment_block_state; update comments set id = '` + factsNewComment + `', node_address = '` + factsNewComment + `' where id = '` + factsDirectPost + `'`,
			`update graph_nodes set made_by = '{}' where id = '` + factsNewComment + `'`, factsCommentGuard, factsNewComment},
		{"the node of a comment removed", dropNodeKeySQL("comment") + newComment, commentRowSQL(factsNewComment, authorAndTimeFilled), `delete from graph_nodes where id = '` + factsNewComment + `'`, factsCommentGuard, factsNewComment},
		{"the document of a comment", newComment, commentRowSQL(factsNewComment, authorAndTimeFilled), documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/b", true), factsCommentGuard, factsNewComment},
		{"the document of a comment that is new with its node", "", newComment + commentRowSQL(factsNewComment, authorAndTimeFilled), documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/b", true), factsCommentGuard, factsNewComment},
		{"the node that a question moves to removed", dropNodeKeySQL("ask") + itemNodeSQL("ask", factsNewAsk) + documentFactSQL("ask", factsNewAsk, "anchored_to", "BAR-1/a", true),
			`delete from ask_block_state; update asks set id = '` + factsNewAsk + `', node_address = '` + factsNewAsk + `' where id = '` + factsAsk + `'`, `delete from graph_nodes where id = '` + factsNewAsk + `'`, factsAskGuard, factsNewAsk},
		{"the node of a question removed", dropNodeKeySQL("ask") + newAsk, askRowSQL(factsNewAsk, authorAndTimeFilled), `delete from graph_nodes where id = '` + factsNewAsk + `'`, factsAskGuard, factsNewAsk},
		{"the document of a question", newAsk, askRowSQL(factsNewAsk, authorAndTimeFilled), documentFactSQL("ask", factsNewAsk, "owned_by", "BAR-1/b", true), factsAskGuard, factsNewAsk},
		{"the document of a question that is new with its node", "", newAsk + askRowSQL(factsNewAsk, authorAndTimeFilled), documentFactSQL("ask", factsNewAsk, "owned_by", "BAR-1/b", true), factsAskGuard, factsNewAsk},
	} {
		for _, order := range []struct {
			name     string
			rowFirst bool
		}{{"the row is judged first", true}, {"the graph is judged first", false}} {
			t.Run(test.name+", "+order.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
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
	type order struct{ name, seed, replace, first, last, constraint, id string }
	orders := []order{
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
	}
	for _, item := range []struct{ name, kind, id, row, constraint string }{
		{"a comment", "comment", factsNewComment, commentRowSQL(factsNewComment, authorAndTimeGiven), factsCommentGuard}, {"a question", "ask", factsNewAsk, askRowSQL(factsNewAsk, authorAndTimeGiven), factsAskGuard},
	} {
		node, document := itemNodeSQL(item.kind, item.id), documentFactSQL(item.kind, item.id, "owned_by", "BAR-1/a", true)
		removeNode := `delete from graph_nodes where id = '` + item.id + `';`
		orders = append(orders,
			order{"the node of " + item.name + " is written again beside the new row, then removed", dropNodeKeySQL(item.kind) + node + document, removeNode + node, item.row, removeNode + removeNode, item.constraint, item.id},
			order{"an older document of " + item.name + " is removed beside the new node and its row", document, "", node + item.row,
				`delete from graph_tuples where from_id = '` + item.id + `'`, item.constraint, item.id},
			order{"the node of " + item.name + " is written again beside a second document, then the row is added", dropNodeKeySQL(item.kind) + node + document, removeNode + node,
				documentFactSQL(item.kind, item.id, "owned_by", "BAR-1/b", true), item.row, item.constraint, item.id})
	}
	for _, test := range orders {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedCommandBar(t, database)
			seedItems(t, database)
			execFixture(t, t.Context(), database, "seed one side of an item", test.seed)
			ctx := context.WithoutCancel(t.Context())
			replacing, first, last := openFactsWriter(t, database, test.replace), openFactsWriter(t, database, test.first), openFactsWriter(t, database, "")
			first.untilItEndsOrWaits(t, database, func() error {
				_, err := first.tx.Exec(ctx, `set constraints all immediate`)
				return err
			})
			replacing.untilItEndsOrWaits(t, database, func() error { return replacing.tx.Commit(ctx) })
			<-first.ended
			last.untilItEndsOrWaits(t, database, func() error { return last.execAndCommit(ctx, test.last) })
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

func TestOneSourceFactsLetTwoWritersOfTwoItemsEnd(t *testing.T) {
	t.Parallel()
	for _, items := range []struct{ name, kind, one, other, seed string }{
		{"comments", "comment", factsDocumentComment, factsNewComment, commentRowSQL(factsNewComment, authorAndTimeGiven)}, {"questions", "ask", factsBlockAsk, factsNewAsk, askRowSQL(factsNewAsk, authorAndTimeGiven)},
	} {
		for _, turns := range []struct {
			name  string
			locks []Owner
		}{{"under the lock of their owner", []Owner{IssueOwner("BAR-1")}}, {"without it", nil}} {
			t.Run(items.name+", "+turns.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a second item", itemNodeSQL(items.kind, items.other)+documentFactSQL(items.kind, items.other, "owned_by", "BAR-1/a", true)+items.seed)
				ctx := context.WithoutCancel(t.Context())
				restate := func(id string) string {
					return documentFactSQL(items.kind, id, "owned_by", "BAR-1/a", true) + `set constraints all immediate;`
				}
				first, second := openFactsWriter(t, database, ""), openFactsWriter(t, database, "")
				if err := LockOwners(ctx, first.tx, turns.locks...); err != nil {
					t.Fatal(err)
				}
				if _, err := first.tx.Exec(ctx, restate(items.one)); err != nil {
					t.Fatal(err)
				}
				second.untilItEndsOrWaits(t, database, func() error {
					if err := LockOwners(ctx, second.tx, turns.locks...); err != nil {
						return err
					}
					return second.execAndCommit(ctx, restate(items.other)+restate(items.one))
				})
				first.err = first.execAndCommit(ctx, restate(items.other))
				<-second.ended
				for _, err := range []error{first.err, second.err} {
					if err != nil && (!ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || turns.locks != nil) {
						t.Errorf("a writer of two items: %v", err)
					}
				}
				execFixture(t, t.Context(), database, "compare each item with the graph", `select comment_guard(id) from comments; select ask_guard(id) from asks`)
			})
		}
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
	removeOneOfTwo := func(pick, kind, id, relation string) string {
		return `delete from graph_tuples where seq = (select ` + pick + `(seq) from graph_tuples where from_kind = '` + kind + `' and from_id = '` + id + `' and kind = '` + relation + `' and asserted)`
	}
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
		{"a comment quotes a document whose address changes", movedDocumentRowSQL, []step{
			{rowWriter, quotingCommentSQL()}, {graphWriter, moveDocumentSQL}, {rowWriter, commit}, {graphWriter, commit},
		}},
		{"a comment quotes a document that is removed", movedDocumentRowSQL, []step{
			{rowWriter, quotingCommentSQL()}, {graphWriter, `delete from artifacts where id = '` + factsMovedDocument + `'`}, {rowWriter, commit}, {graphWriter, commit},
		}},
		{"each removes one of two equal facts about a comment", documentFactSQL("comment", factsComment, "anchored_to", "BAR-1/a", true), []step{
			{rowWriter, removeOneOfTwo("min", "comment", factsComment, "anchored_to")}, {graphWriter, removeOneOfTwo("max", "comment", factsComment, "anchored_to")},
			{rowWriter, commit}, {graphWriter, commit},
		}},
		{"each removes one of two equal facts about a question", documentFactSQL("ask", factsBlockAsk, "part_of", "BAR-1/a", true), []step{
			{rowWriter, removeOneOfTwo("min", "ask", factsBlockAsk, "part_of")}, {graphWriter, removeOneOfTwo("max", "ask", factsBlockAsk, "part_of")},
			{rowWriter, commit}, {graphWriter, commit},
		}},
	} {
		for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
			t.Run(test.name+", at "+string(level), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedCommandBar(t, database)
				seedItems(t, database)
				execFixture(t, t.Context(), database, "seed a node without a row", test.node)
				before := commandBarOf(t, database) + itemsOf(t, database)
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
					state := ReadSQLState(refused[i])
					if !state.Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(state.PgError().Message, string(level)) {
						t.Errorf("the writer of the %s answered %v, want a refusal that names %s", name, refused[i], level)
					}
				}
				if commandBarOf(t, database)+itemsOf(t, database) != before {
					t.Error("a writer at a fixed snapshot changed a row or its facts")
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

func TestOneSourceFactsWaitForNoWriterOfAnItemOrItsNode(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	execFixture(t, t.Context(), database, "seed a node without a row", itemNodeSQL("comment", factsNewComment)+documentFactSQL("comment", factsNewComment, "owned_by", "BAR-1/a", true))
	openFactsWriter(t, database, `update graph_nodes set state = 'gone' where kind in ('ask', 'comment'); update comments set body = 'x'; update asks set question = 'x'`)
	for _, test := range []struct{ name, write string }{
		{"a fact about a comment", documentFactSQL("comment", factsComment, "anchored_to", "BAR-1/a", true)},
		{"a fact about a question", documentFactSQL("ask", factsAsk, "anchored_to", "BAR-1/a", true)},
		{"a new comment", commentRowSQL(factsNewComment, authorAndTimeFilled)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := commitOf(t.Context(), database, `set local lock_timeout = '1s';`+test.write); err != nil {
				t.Errorf("a write beside an open writer of the nodes and the rows: %v", err)
			}
		})
	}
}

func TestOneSourceFactsRefuseTruncate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	before := itemsOf(t, database)
	for _, test := range []struct{ name, write, code, want string }{
		{"the nodes, which other tables name", `truncate graph_nodes`, pgerrcode.FeatureNotSupported, "foreign key"},
		{"the nodes and every table that names them", `truncate graph_nodes cascade`, pgerrcode.ObjectNotInPrerequisiteState, "cannot truncate graph_nodes"},
		{"the facts", `truncate graph_tuples`, pgerrcode.ObjectNotInPrerequisiteState, "cannot truncate graph_tuples"},
		{"the nodes as a replica", `set local session_replication_role = replica; truncate graph_nodes cascade`, pgerrcode.ObjectNotInPrerequisiteState, "cannot truncate graph_nodes"},
		{"the facts as a replica", `set local session_replication_role = replica; truncate graph_tuples`, pgerrcode.ObjectNotInPrerequisiteState, "cannot truncate graph_tuples"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := commitOf(t.Context(), database, test.write)
			if state := ReadSQLState(err); !state.Is(test.code) || !strings.Contains(state.PgError().Message, test.want) {
				t.Errorf("the commit answered %v, want %s and %q", err, test.code, test.want)
			}
		})
	}
	if after := itemsOf(t, database); after != before {
		t.Errorf("the refused commits left\n%s\nwant\n%s", after, before)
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
			requireCompared(t, err, "command_bar_follows_graph", test.want)
		})
	}
}

func requireCompared(t *testing.T, err error, comparison, stopsAt string) {
	t.Helper()
	if stopsAt == "" {
		if err != nil {
			t.Fatalf("the comparison stopped: %v", err)
		}
		return
	}
	if want := comparison + ": " + stopsAt + " (SQLSTATE"; err == nil || !strings.Contains(err.Error(), want) {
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
			requireCompared(t, err, "command_bar_follows_graph", test.want)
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
	requireComparedBesideWrites(t, database, commandBarCompared, "going_events", factsOlderServerWrites+runNodeSQL(factsNewRun, factsNewRun))
}

func requireComparedBesideWrites(t *testing.T, database *Store, comparison int, read, write string) {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	var backend int32
	if err := holder.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `lock table `+read+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	compared := make(chan error, 1)
	go func() {
		compared <- database.migrate(context.WithoutCancel(t.Context()), migrationsThrough(t, comparison))
	}()
	testwait.Until(t, "the comparison to wait for "+read, func() (struct{}, bool) {
		select {
		case err := <-compared:
			t.Fatalf("the comparison ended while %s was held: %v", read, err)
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
		if _, err := tx.Exec(t.Context(), `set local lock_timeout = '1s';`+write); err != nil {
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
