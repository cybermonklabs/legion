//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type sessionEntry struct {
	name, table string
	inserts     []string
	where       string
	viewer      *Viewer
	reached     bool
}

const (
	carolWrites = `{"kind":"user","id":"carol"}`
	agentWrites = `{"kind":"session","id":"{session}"}`
	knownAgent  = `insert into agent_sessions (id, person, project_key, placed_by_broker) values ('known', 'dave', 'SEEDB', true) on conflict do nothing`
)

var carolSeesAll = &Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA", "SEEDB"}}

var sessionEntries = []sessionEntry{
	{name: "a message to the agent", table: "messages",
		inserts: []string{`insert into messages (id, author, body, target) values ('{id}', '` + carolWrites + `', 'A question.', 'session:{session}')`}},
	{name: "a message to the agent by a recorded writer", table: "messages", viewer: carolSeesAll,
		inserts: []string{`insert into messages (id, author, body, target) values ('{id}', '` + carolWrites + `', 'A question.', 'session:{session}')`}},
	{name: "a message of the agent", table: "messages",
		inserts: []string{`insert into messages (id, author, body, target) values ('{id}', '` + agentWrites + `', 'An answer.', 'person:carol')`}},
	{name: "a message that a person sends through the agent", table: "messages",
		inserts: []string{`insert into messages (id, author, body, target) values ('{id}', '{"kind":"user","id":"carol","act":{"session":"{session}"}}', 'Words.', 'person:dave')`}},
	{name: "the event of a message to the agent", table: "events", where: "t.payload ->> 'id' = '{id}'",
		inserts: []string{
			`insert into messages (id, author, body, target) values ('{id}', '` + carolWrites + `', 'A question.', 'session:{session}')`,
			`insert into events (seq, notify, type, actor, payload) values (1, false, 'message.created', '` + carolWrites + `', '{"id":"{id}"}')`,
		}},
	{name: "the event of a message of the agent", table: "events", where: "t.payload ->> 'id' = '{id}'",
		inserts: []string{
			`insert into messages (id, author, body, target) values ('{id}', '` + agentWrites + `', 'An answer.', 'person:carol')`,
			`insert into events (seq, notify, type, actor, payload) values (1, false, 'message.created', '` + agentWrites + `', '{"id":"{id}"}')`,
		}},
	{name: "a direct post to the agent", table: "comments",
		inserts: []string{`insert into comments (id, author, body, direct_session_id) values ('{id}', '` + carolWrites + `', 'A question.', '{session}')`}},
	{name: "a direct post to the agent by a recorded writer", table: "comments", viewer: carolSeesAll,
		inserts: []string{`insert into comments (id, author, body, direct_session_id) values ('{id}', '` + carolWrites + `', 'A question.', '{session}')`}},
	{name: "a direct post of the agent", table: "comments",
		inserts: []string{`insert into comments (id, author, body, direct_session_id) values ('{id}', '` + agentWrites + `', 'An answer.', '{session}')`}},
	{name: "a direct post of the agent to one with a project", table: "comments",
		inserts: []string{knownAgent, `insert into comments (id, author, body, direct_session_id) values ('{id}', '` + agentWrites + `', 'An answer.', 'known')`}},
	{name: "a direct post that a person sends through the agent to one with a project", table: "comments",
		inserts: []string{knownAgent, `insert into comments (id, author, body, direct_session_id) values ('{id}', '{"kind":"user","id":"carol","act":{"session":"{session}"}}', 'Words.', 'known')`}},
	{name: "the event of a direct post to the agent", table: "events", where: "t.payload ->> 'id' = '{id}'",
		inserts: []string{
			`insert into comments (id, author, body, direct_session_id) values ('{id}', '` + carolWrites + `', 'A question.', '{session}')`,
			`insert into events (seq, notify, type, actor, payload) values (1, false, 'comment.created', '` + carolWrites + `', '{"id":"{id}"}')`,
		}},
	{name: "a broadcast that goes to the agent as a direct post", table: "broadcasts",
		inserts: []string{
			`insert into broadcasts (id, author, body, delivery) values ('{id}', '` + carolWrites + `', 'For all.', 'btw')`,
			`insert into comments (author, body, direct_session_id, broadcast_id, broadcast_position) values ('` + carolWrites + `', 'For all.', '{session}', '{id}', 0)`,
		}},
	{name: "a broadcast that goes to the agent", table: "broadcasts",
		inserts: []string{
			`insert into broadcasts (id, author, body, delivery) values ('{id}', '` + carolWrites + `', 'For all.', 'btw')`,
			`insert into messages (author, body, target, broadcast_id, broadcast_position) values ('` + carolWrites + `', 'For all.', 'session:{session}', '{id}', 0)`,
		}},
	{name: "a file in the agent's conversation", table: "artifacts",
		inserts: []string{`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('{id}', '{session}', 'notes-{id}', 'Notes', 'file', '` + carolWrites + `')`}},
	{name: "a file in the agent's conversation by a recorded writer", table: "artifacts", viewer: carolSeesAll,
		inserts: []string{`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('{id}', '{session}', 'notes-{id}', 'Notes', 'file', '` + carolWrites + `')`}},
	{name: "a version of a file in the agent's conversation", table: "artifact_versions",
		inserts: []string{
			`insert into artifacts (id, session_id, slug, name, kind, created_by) values (md5('{id}')::uuid, '{session}', 'notes-{id}', 'Notes', 'file', '` + carolWrites + `')`,
			`insert into artifact_versions (id, artifact_id, number, content, authors) values ('{id}', md5('{id}')::uuid, 1, 'words', '[` + carolWrites + `]')`,
		}},
	{name: "a message of the agent to one with a project", table: "messages",
		inserts: []string{knownAgent, `insert into messages (id, author, body, target) values ('{id}', '` + agentWrites + `', 'An answer.', 'session:known')`}},
	{name: "a message that a person sends through the agent to one with a project", table: "messages",
		inserts: []string{knownAgent, `insert into messages (id, author, body, target) values ('{id}', '{"kind":"user","id":"carol","act":{"session":"{session}"}}', 'Words.', 'session:known')`}},
	{name: "a file of the agent in the conversation of one with a project", table: "artifacts",
		inserts: []string{knownAgent, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ('{id}', 'known', 'notes-{id}', 'Notes', 'file', '` + agentWrites + `')`}},
	{name: "a version by the agent of a file in the conversation of one with a project", table: "artifact_versions",
		inserts: []string{knownAgent,
			`insert into artifacts (id, session_id, slug, name, kind, created_by) values (md5('{id}')::uuid, 'known', 'notes-{id}', 'Notes', 'file', '` + carolWrites + `')`,
			`insert into artifact_versions (id, artifact_id, number, content, authors) values ('{id}', md5('{id}')::uuid, 1, 'words', '[` + agentWrites + `]')`,
		}},
	{name: "the agent's title", table: "session_titles", where: "t.session_id = '{session}'",
		inserts: []string{`insert into session_titles (session_id, title, titled_at, writer_actor) values ('{session}', 'A title', now(), '` + agentWrites + `')`}},
	{name: "the agent's error text on a message", table: "message_deliveries", where: "t.message_id = '{id}'",
		inserts: []string{
			`insert into messages (id, issue_key, author, body) values ('{id}', 'KEYCASE-2', '` + carolWrites + `', 'Words.')`,
			`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ('{id}', 1, 'btw', '{session}', 'sent')`,
			`update message_deliveries set state = 'failed', error = 'Words of the agent.', error_author = '` + agentWrites + `' where message_id = '{id}'`,
		}},
	{name: "the agent's error text on a comment", table: "comment_deliveries", where: "t.comment_id = '{id}'",
		inserts: []string{
			`insert into comments (id, issue_key, author, body) values ('{id}', 'KEYCASE-2', '` + carolWrites + `', 'Words.')`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('{id}', 'session:{session}', 1, 'btw', 'sent')`,
			`update comment_deliveries set state = 'failed', error = 'Words of the agent.', error_author = '` + agentWrites + `' where comment_id = '{id}'`,
		}},
	{name: "the agent's answer in a definition", table: "definitions",
		inserts: []string{
			`insert into asks (id, issue_key, author, question) values (md5('{id}')::uuid, 'KEYCASE-2', '` + carolWrites + `', 'Which lane?')`,
			`insert into definitions (id, person, ask_id, words, writer, agent_question) values ('{id}', 'carol', md5('{id}')::uuid, '{lane}', '{session}', 'What is a lane?')`,
			`update definitions set agent_answer = 'Words of the agent.', agent_answered_at = now() where id = '{id}'`,
		}},
	{name: "a tie of the agent to its person", table: "session_owners", where: "t.session_id = '{session}'", reached: true,
		inserts: []string{`insert into session_owners (session_id, login) values ('{session}', 'carol')`}},
	{name: "a suggestion that names the agent", table: "write_suggestions", reached: true,
		inserts: []string{`insert into write_suggestions (id, source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
			values ('{id}', 'issue', 'KEYCASE-1', 'user', 'carol', 'related', 0, 'session', '{session}')`}},
	{name: "a person's settings for the agent", table: "events", where: "t.type = 'user_agent_state.updated' and t.payload ->> 'session_id' = '{session}'", reached: true,
		inserts: []string{`insert into events (seq, notify, type, actor, payload) values (1, false, 'user_agent_state.updated', '` + carolWrites + `', '{"login":"carol","session_id":"{session}"}')`}},
	{name: "a link of an issue to the agent", table: "graph_tuples", where: "t.to_kind = 'session' and t.to_id = '{session}'", reached: true,
		inserts: []string{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', 'KEYCASE-2', 'mentions', 'session', '{session}', now(), '` + carolWrites + `', 0)`}},
	{name: "the agent's node", table: "graph_nodes", where: "t.kind = 'session' and t.id = '{session}'", reached: true,
		inserts: []string{`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('session', '{session}', 'session', 'project', 'live', now(), '` + agentWrites + `', 0) on conflict (kind, id) do update set made_at = now()`}},
	{name: "a step that the agent makes", table: "workflow_nodes",
		where: "t.kind = 'step' and t.id = '{id}'",
		inserts: []string{`insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('step', '{id}', 'step', 'project', 'live', now(), '` + agentWrites + `', 0)`}},
	{name: "a link of a step to the agent", table: "workflow_tuples", where: "t.to_kind = 'session' and t.to_id = '{session}'", reached: true,
		inserts: []string{
			`insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('step', '{id}', 'step', 'project', 'live', now(), '` + carolWrites + `', 0, 'SEEDB')`,
			`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('step', '{id}', 'by', 'session', '{session}', now(), '` + carolWrites + `', 0)`,
		}},
	{name: "a reference to the agent", table: "refs", where: "t.to_kind = 'session' and t.to_id = '{session}'", reached: true,
		inserts: []string{`insert into refs (from_kind, from_id, to_kind, to_id) values ('issue', 'KEYCASE-2', 'session', '{session}')`}},
	{name: "a document's block that names the agent", table: "block_refs", where: "t.artifact_id = '{id}'", reached: true,
		inserts: []string{
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values ('{id}', 'KEYCASE-2', 'SEEDB', 'plan-{id}', 'Plan', 'doc', '` + carolWrites + `')`,
			`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values ('{id}', 'b1', '{id}#b1', 'session', '{session}', 'mentions', 1)`,
		}},
	{name: "a question's block that names the agent", table: "ask_block_refs", where: "t.ask_id = '{id}'", reached: true,
		inserts: []string{
			`insert into asks (id, issue_key, author, question) values ('{id}', 'KEYCASE-2', '` + carolWrites + `', 'A question?')`,
			`insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind) values ('{id}', 'b1', 'ask/{id}#b1', 'session', '{session}', 'mentions')`,
		}},
	{name: "a comment's block that names the agent", table: "comment_block_refs", where: "t.comment_id = '{id}'", reached: true,
		inserts: []string{
			`insert into comments (id, issue_key, author, body) values ('{id}', 'KEYCASE-2', '` + carolWrites + `', 'Words.')`,
			`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values ('{id}', 'b1', 'comment/{id}#b1', 'session', '{session}', 'mentions')`,
		}},
	{name: "a message's block that names the agent", table: "message_block_refs", where: "t.message_id = '{id}'", reached: true,
		inserts: []string{
			`insert into messages (id, issue_key, author, body) values ('{id}', 'KEYCASE-2', '` + carolWrites + `', 'Words.')`,
			`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind) values ('{id}', 'b1', 'message/{id}#b1', 'session', '{session}', 'mentions')`,
		}},
}

var sessionReadsWithoutAnEntry = map[string]string{
	"agent_sessions_first_use":                 "it takes a lock",
	"agent_sessions_row_security_propagate":    "the row is there",
	"agent_sessions_row_security_stamp":        "the row is there",
	"artifact_reviews_row_security_stamp":      "a review is about a document, which has a project",
	"decision_keeps_row_security_stamp":        "a person writes it",
	"going_request_sources_row_security_stamp": "the source of an agent without a row waits, as TestARowWithoutItsSourceIsNotFinished shows",
	"going_requests_row_security_stamp":        "a person writes it",
	"going_runs_row_security_stamp":            "a person writes it",
	"user_document_reads_row_security_stamp":   "a person writes it",
	"components_row_security_propagate":        "it compares the keys of links, whose stamps have entries",
	"graph_nodes_row_security_propagate":       "it compares the keys of links, whose stamps have entries",
	"dispatch_lock_graph_inputs":               "it takes locks",
	"dispatch_agent_standings":                 "it answers what a reader sees and stores nothing",
	"dispatch_search_items_statement":          "it answers what a reader sees and stores nothing",
	"dispatch_session_ask_keys":                "it answers what a reader sees and stores nothing",
	"dispatch_session_last_event_keys":         "it answers what a reader sees and stores nothing",
	"dispatch_session_write_event_keys":        "it answers what a reader sees and stores nothing",
	"dispatch_lock_going_inputs":               "it takes a lock",
	"dispatch_recipient_keys":                  "the entries of messages reach it",
	"dispatch_title_writer_keys":               "the agent's title reaches it",
	"dispatch_writer_keys":                     "each entry with a writer reaches it",
	"dispatch_stamp_search_record":             "TestASearchOfAnAgentWaitsForItsProject holds its own wait",
	"session_history_complete_check":           "it refuses a boundary that a stored row contradicts",
}

func (e sessionEntry) id(side, at int) string {
	return fmt.Sprintf("c%d000000-0000-4000-8000-%012d", side, at)
}

func (e sessionEntry) in(text, id, session string) string {
	return strings.NewReplacer("{id}", id, "{session}", session).Replace(text)
}

func (e sessionEntry) row(id, session string) string {
	if e.where == "" {
		return e.in("t.id = '{id}'", id, session)
	}
	return e.in(e.where, id, session)
}

func (e sessionEntry) write(t *testing.T, database *Store, id, session string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if e.viewer != nil {
			if err := SetViewer(t.Context(), tx, *e.viewer); err != nil {
				return err
			}
		}
		for _, insert := range e.inserts {
			if _, err := tx.Exec(t.Context(), e.in(insert, id, session)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store %s: %v", e.name, err)
	}
}

func placeSession(t *testing.T, database *Store, session string, project any) {
	t.Helper()
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys, used_without_list_by)
		values ($1, $2, case when $2::text is not null then true end, '{}', '{}')
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`, session, project)
}

func fillEntries(t *testing.T, database *Store) {
	t.Helper()
	for range 2 {
		for _, table := range []string{"artifact_versions", "artifacts", "messages", "comments", "broadcasts", "session_titles", "events", "message_deliveries", "comment_deliveries", "definitions", "workflow_nodes"} {
			statement, err := RowSecurityClasses.fillStatement(table)
			if err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `insert into key_fills (table_name, started_at) values ($1, now()) on conflict (table_name) do nothing`, table); err != nil {
					return err
				}
				if _, err := tx.Exec(t.Context(), `select set_config($1, $2, true)`, keyFillTable, table); err != nil {
					return err
				}
				var filled int64
				return tx.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&filled)
			}); err != nil {
				t.Fatalf("fill %s: %v", table, err)
			}
		}
	}
}

// TestNoKeyIsDecidedByASessionWithoutItsProject stores each entry before its session has a row, or while the row names no
// project, and gives the session its project afterwards. In the end the entry holds the same keys as one that was stored
// after the session had its project. Until then an entry that waits counts as unfilled. The control stamps without the
// wait, and then each of those entries keeps other keys.
func TestNoKeyIsDecidedByASessionWithoutItsProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)

	const early = "placed-first"
	placeSession(t, database, early, "SEEDA")
	want := make([]string, len(sessionEntries))
	for at, entry := range sessionEntries {
		entry.write(t, database, entry.id(1, at), early)
		want[at] = storedKeys(t, database, entry.table, entry.row(entry.id(1, at), early))
		if !strings.Contains(want[at], "SEEDA") {
			t.Errorf("%s holds %q beside a session of SEEDA, want the project", entry.name, want[at])
		}
	}
	late := func(side int, session string, before func()) []string {
		t.Helper()
		before()
		for at, entry := range sessionEntries {
			entry.write(t, database, entry.id(side, at), session)
			var unfilled bool
			if err := database.Pool.QueryRow(t.Context(), "select "+RowSecurityClasses.unfilledRow(entry.table, "t")+" from "+pgx.Identifier{"public", entry.table}.Sanitize()+
				" t where "+entry.row(entry.id(side, at), session)).Scan(&unfilled); err != nil {
				t.Fatal(err)
			}
			if side != 4 && unfilled == entry.reached {
				t.Errorf("%s: %s is unfilled: %t, want %t", session, entry.name, unfilled, !entry.reached)
			}
		}
		placeSession(t, database, session, "SEEDA")
		fillEntries(t, database)
		contentExec(t, database, `delete from key_fills`)
		held := make([]string, len(sessionEntries))
		for at, entry := range sessionEntries {
			held[at] = storedKeys(t, database, entry.table, entry.row(entry.id(side, at), session))
		}
		return held
	}
	for side, before := range map[int]func(string){2: func(string) {}, 3: func(session string) { placeSession(t, database, session, nil) }} {
		session := map[int]string{2: "without-a-row", 3: "without-a-project"}[side]
		for at, held := range late(side, session, func() { before(session) }) {
			if held != want[at] {
				t.Errorf("%s: %s ends with %q, want %q as beside a session that was placed first", session, sessionEntries[at].name, held, want[at])
			}
		}
	}

	waiting := map[string]bool{}
	for _, entry := range sessionEntries {
		if !entry.reached {
			waiting[entry.table] = true
		}
	}
	for _, table := range slices.Sorted(maps.Keys(waiting)) {
		stamp, err := RowSecurityClasses.stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		const waits = "if awaited and "
		if strings.Count(stamp, waits) != 1 {
			t.Fatalf("the stamp of %s waits at %d places for a session without its project, want one", table, strings.Count(stamp, waits))
		}
		changeRow(t, database, strings.NewReplacer(waits, "if false and ", "if answer_awaited and ", "if false and ").Replace(stamp))
	}
	for at, held := range late(4, "without-a-row-control", func() {}) {
		if entry := sessionEntries[at]; (held == want[at]) != entry.reached {
			t.Errorf("control: with a stamp that does not wait, %s ends with %q beside %q", entry.name, held, want[at])
		}
	}
}

// TestASessionThatNobodyKnowsLeavesAnEntryToItsWriter: once the fill has begun a table, a session without a row is one that
// no request has used. An entry that names it is its writer's, and never one that has no project for everybody. A table
// whose fill has not begun still waits, and the fill itself never does.
func TestASessionThatNobodyKnowsLeavesAnEntryToItsWriter(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const waits, carols = "- - - {}", "- person:carol {person:carol} {}"
	entries := sessionEntries[:3]
	expect := func(when string, side int, want [3]string) {
		t.Helper()
		for at, entry := range entries {
			id := entry.id(side, at)
			entry.write(t, database, id, "unknown")
			if held := storedKeys(t, database, entry.table, entry.row(id, "unknown")); held != want[at] {
				t.Errorf("%s, %s holds %q, want %q", when, entry.name, held, want[at])
			}
			contentExec(t, database, `update messages set edited_at = now() where id = $1`, id)
			if held := storedKeys(t, database, entry.table, entry.row(id, "unknown")); held != want[at] {
				t.Errorf("%s, %s holds %q after a later save, want %q", when, entry.name, held, want[at])
			}
		}
	}
	expect("before the fill", 1, [3]string{waits, waits, waits})
	contentExec(t, database, `insert into key_fills (table_name, started_at) values ('comments', now())`)
	expect("once the fill has begun another table", 2, [3]string{waits, waits, waits})
	contentExec(t, database, `insert into key_fills (table_name, started_at) values ('messages', now())`)
	expect("once the fill has begun the table", 3, [3]string{carols, carols, "- session:unknown {person:carol} {}"})
	contentWant(t, database, `select string_agg(recipient_decided, ' ' order by id) from messages where id::text like 'c3%'`, "seen "+RecipientAbsent+" seen")
}

// TestEachReadOfASessionsRowIsJudged: a function that takes the lack of a session's row for an answer needs an entry above,
// also where it leaves the reading to the function that computes a writer's keys.
func TestEachReadOfASessionsRowIsJudged(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	judged := maps.Clone(sessionReadsWithoutAnEntry)
	for _, entry := range sessionEntries {
		stamp := entry.table
		if RowSecurityClasses[entry.table].WriterWhen != "" {
			stamp += "_" + directStamp
		}
		judged[stamp+"_row_security_stamp"] = entry.name
	}
	rows, err := database.Pool.Query(t.Context(), `select distinct proname::text from pg_proc
		where pronamespace = 'public'::regnamespace and prosrc ~ '\m(agent_sessions|dispatch_(title_)?writer_keys)\M' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range reads {
		if judged[name] == "" {
			t.Errorf("%s reads agent_sessions: add an entry to sessionEntries, or say in sessionReadsWithoutAnEntry why the lack of a row decides nothing", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(judged)) {
		if !slices.Contains(reads, name) {
			t.Errorf("%s no longer reads agent_sessions: take it out of the lists here", name)
		}
	}
}
