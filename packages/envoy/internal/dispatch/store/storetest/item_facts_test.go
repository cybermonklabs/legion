package storetest_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	handID     = "0a000000-0000-4000-8000-000000000001"
	handSpec   = "0a000000-0000-4000-8000-0000000000d1"
	handNotes  = "0a000000-0000-4000-8000-0000000000d2"
	handUpload = "0a000000-0000-4000-8000-0000000000d3"
)

var (
	handAt       = time.Date(2026, 3, 1, 9, 30, 0, 120_000_000, time.UTC)
	handEndedAt  = time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	handPerson   = model.Actor{Kind: "user", ID: "Alice"}
	handSession  = model.Actor{Kind: "session", ID: "s-worker", Owner: new("Bob"), Act: &model.ActorAct{Session: "s-worker"}}
	handStranger = model.Actor{Kind: "system", ID: "importer"}
)

func openHandWritten(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('HAND', 'Rows by hand', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('HAND-1', 'HAND', 1, 'The rows', '{"kind":"user","id":"alice"}', 'n');
		insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, created_by, created_at) values
			('`+handSpec+`', 'HAND-1', 'HAND', null, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}', '2026-02-01Z'),
			('`+handNotes+`', null, 'HAND', null, 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}', '2026-02-01Z'),
			('`+handUpload+`', null, null, 's-worker', 'upload', 'upload.md', 'doc', false, '{"kind":"user","id":"alice"}', '2026-02-01Z');
	`); err != nil {
		t.Fatalf("seed the issue and its documents: %v", err)
	}
	return database
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	return string(text)
}

func graphOf(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select jsonb_build_array('node', kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)::text from graph_nodes
		union all
		select jsonb_build_array('fact', from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)::text from graph_tuples
		order by 1`)
	if err != nil {
		t.Fatalf("read the graph: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the graph: %v", err)
	}
	return held
}

func requireSameGraph(t *testing.T, got, want []string) {
	t.Helper()
	counts := map[string]int{}
	for _, row := range got {
		counts[row]++
	}
	for _, row := range want {
		counts[row]--
	}
	var rows []string
	for row, count := range counts {
		for ; count > 0; count-- {
			rows = append(rows, "only the row written by hand: "+row)
		}
		for ; count < 0; count++ {
			rows = append(rows, "only the server:              "+row)
		}
	}
	slices.Sort(rows)
	for _, row := range rows {
		t.Error(row)
	}
}

func TestAHandWrittenRowHasTheFactsThatTheServerWrites(t *testing.T) {
	t.Parallel()
	act := &model.ActorAct{Session: "s-worker", SessionProven: true, Agent: model.ActAgentCommandBar}
	answer := model.AskAnswer{User: "Carol", Selected: []string{"Yes & no", `a "b" <c>`}, Text: new("Both."), At: handEndedAt, Act: act}
	plain := model.AskAnswer{User: "carol", At: handEndedAt.Add(1500 * time.Microsecond)}
	declined := model.AskResolution{
		Kind: model.AskResolutionDeclined, Reason: "Not mine.", DispatchWords: "Ask <again>.", At: handEndedAt,
		Actor: model.Actor{Kind: "user", ID: "carol", Act: &model.ActorAct{TokenID: "t1", TokenName: "laptop", Scopes: []string{"read", "write"}}},
	}
	question := func(author model.Actor, project string, parties []string, places graphstore.AskPlaces) ([]graphstore.Node, []graphstore.Tuple) {
		nodes, facts := graphstore.AskFacts(handID, project, parties, author, handAt, graphstore.NoEvent, places)
		return nodes, facts
	}
	ended := func(t *testing.T, nodes []graphstore.Node, facts []graphstore.Tuple, state string, answer *model.AskAnswer, resolution *model.AskResolution, who model.Actor, at time.Time) ([]graphstore.Node, []graphstore.Tuple) {
		change := asks.Recorded(state, answer, resolution)
		change.Who, change.At, change.Event = who, at, graphstore.NoEvent
		people, answers, err := asks.AnswerFacts(handID, change, nil, nil)
		if err != nil {
			t.Fatalf("the facts of the answer: %v", err)
		}
		return append(nodes, people...), append(facts, answers...)
	}
	comment := func(author model.Actor, anchor, owner, project string, parties []string) ([]graphstore.Node, []graphstore.Tuple) {
		node, facts := graphstore.CommentFacts(nil, handID, author, handAt, graphstore.NoEvent, anchor, owner, project, parties)
		people, authored, _ := graphstore.AuthorFacts(graphstore.KindComment, handID, author, handAt, graphstore.NoEvent)
		return append([]graphstore.Node{node}, people...), append(facts, authored...)
	}
	for _, row := range []struct {
		name   string
		insert string
		args   []any
		want   func(t *testing.T) ([]graphstore.Node, []graphstore.Tuple)
	}{
		{
			name: "an answered question of a document that quotes another, with a follower",
			insert: `with asked as (
					insert into asks (id, artifact_id, anchor, author, question, state, answer, created_at)
					values ($1, $2, jsonb_build_object('artifact_id', $3::text), $4, 'Which one?', 'answered', $5, $6) returning id)
				insert into ask_followers (ask_id, session_id, since) select id, 's-reader', $7 from asked`,
			args: []any{handID, handNotes, handSpec, encoded(t, handSession), encoded(t, answer), handAt, handEndedAt},
			want: func(t *testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				nodes, facts := question(handSession, "HAND", nil, graphstore.AskPlaces{Anchor: "HAND-1/spec", Owner: "HAND/notes"})
				nodes, facts = ended(t, nodes, facts, asks.StateAnswered, &answer, nil, model.Actor{Kind: "user", ID: "Carol", Act: act}, handEndedAt)
				reader := model.Actor{Kind: "session", ID: "s-reader"}
				return append(nodes, graphstore.SessionNode("s-reader", reader, handEndedAt, graphstore.NoEvent)),
					append(facts, asks.FollowedBy(handID, "s-reader", true, reader, handEndedAt, graphstore.NoEvent))
			},
		},
		{
			name: "an answer without words that chose nothing, and the author as follower",
			insert: `with asked as (
					insert into asks (id, issue_key, author, question, state, answer, created_at)
					values ($1, 'HAND-1', $2, 'Which one?', 'answered', $3, $4) returning id)
				insert into ask_followers (ask_id, session_id, since) select id, 's-worker', $4 from asked`,
			args: []any{handID, encoded(t, handSession), encoded(t, plain), handAt},
			want: func(t *testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				nodes, facts := question(handSession, "HAND", nil, graphstore.AskPlaces{})
				nodes, facts = ended(t, nodes, facts, asks.StateAnswered, &plain, nil, model.Actor{Kind: "user", ID: "carol"}, plain.At)
				return nodes, append(facts, asks.FollowedBy(handID, "s-worker", true, handSession, handAt, graphstore.NoEvent))
			},
		},
		{
			name: "a declined question in a block",
			insert: `insert into asks (id, issue_key, block_id, block_artifact_id, author, question, state, resolution, created_at)
				values ($1, 'HAND-1', 'q1', $2, $3, 'Which one?', 'resolved', $4, $5)`,
			args: []any{handID, handSpec, encoded(t, handPerson), encoded(t, declined), handAt},
			want: func(t *testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				nodes, facts := question(handPerson, "HAND", nil, graphstore.AskPlaces{Anchor: "HAND-1/spec", Document: "HAND-1/spec"})
				return ended(t, nodes, facts, asks.StateResolved, nil, &declined, declined.Actor, handEndedAt)
			},
		},
		{
			name:   "an open question of nobody whom the graph names",
			insert: `insert into asks (id, issue_key, author, question, created_at) values ($1, 'HAND-1', $2, 'Which one?', $3)`,
			args:   []any{handID, encoded(t, handStranger), handAt},
			want: func(*testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				return question(handStranger, "HAND", nil, graphstore.AskPlaces{})
			},
		},
		{
			name: "a comment on a passage of its document",
			insert: `insert into comments (id, artifact_id, anchor, author, body, created_at)
				values ($1, $2::uuid, jsonb_build_object('artifact_id', $2::uuid), $3, 'Here.', $4)`,
			args: []any{handID, handNotes, encoded(t, handPerson), handAt},
			want: func(*testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				return comment(handPerson, "HAND/notes", "HAND/notes", "HAND", nil)
			},
		},
		{
			name:   "a comment on the file of a conversation",
			insert: `insert into comments (id, artifact_id, author, body, created_at) values ($1, $2, $3, 'Here.', $4)`,
			args:   []any{handID, handUpload, encoded(t, handSession), handAt},
			want: func(*testing.T) ([]graphstore.Node, []graphstore.Tuple) {
				return comment(handSession, "", "agent/s-worker/upload", "", []string{graphstore.PartySession("s-worker")})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			byHand, byServer := openHandWritten(t), openHandWritten(t)
			if _, err := byHand.Pool.Exec(t.Context(), row.insert, row.args...); err != nil {
				t.Fatalf("insert the row: %v", err)
			}
			nodes, stated := row.want(t)
			if err := pgx.BeginFunc(t.Context(), byServer.Pool, func(tx pgx.Tx) error {
				return graphstore.Write(t.Context(), tx, nodes, stated)
			}); err != nil {
				t.Fatalf("write the facts of the server: %v", err)
			}
			requireSameGraph(t, graphOf(t, byHand), graphOf(t, byServer))
			var unnamed int
			if err := byHand.Pool.QueryRow(t.Context(), `
				select count(*) from (
					select id::text, node_kind, node_address from asks union all select id::text, node_kind, node_address from comments
					union all select ask_id::text, node_kind, node_address from ask_followers) held (id, kind, address)
				where kind is null or address is distinct from id`).Scan(&unnamed); err != nil || unnamed != 0 {
				t.Errorf("%d rows do not name their node (%v), want none", unnamed, err)
			}
		})
	}
}

func TestAHandWrittenRowOfAnAnswerSaysWhoActedForThePerson(t *testing.T) {
	t.Parallel()
	database := openHandWritten(t)
	act := model.ActorAct{Session: "s-worker", SessionProven: true, Agent: model.ActAgentCommandBar}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into asks (id, issue_key, author, question, state, answer) values ($1, 'HAND-1', '{"kind":"user","id":"alice"}', 'Which one?', 'answered', $2)`,
		handID, encoded(t, model.AskAnswer{User: "carol", At: handEndedAt, Act: &act})); err != nil {
		t.Fatalf("insert the answered question: %v", err)
	}
	var stated string
	if err := database.Pool.QueryRow(t.Context(), `
		select to_id from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'answer_act' and to_kind = 'value' and asserted`,
		handID).Scan(&stated); err != nil {
		t.Fatalf("read who acted for the person: %v", err)
	}
	if want := encoded(t, act); stated != want {
		t.Errorf("the graph says that %s acted, want %s", stated, want)
	}
}

func TestAHandWrittenRowGetsANodeUnlessItsStatementNamesOne(t *testing.T) {
	t.Parallel()
	database := openHandWritten(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, insert := range []string{
		`insert into comments (id, issue_key, author, body, node_kind, node_address) values ($1, 'HAND-1', '{"kind":"user","id":"alice"}', 'Here.', null, null)`,
		`insert into asks (id, issue_key, author, question, node_kind, node_address) values ($1, 'HAND-1', '{"kind":"user","id":"alice"}', 'Which one?', null, null)`,
		`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1, 's-reader', null, null)`,
	} {
		if _, err := tx.Exec(t.Context(), insert, handID); err != nil {
			t.Fatalf("%s: %v", insert, err)
		}
	}
	var nodes, facts int
	if err := tx.QueryRow(t.Context(), `
		select (select count(*) from graph_nodes where id = $1), (select count(*) from graph_tuples where from_id = $1)`, handID).Scan(&nodes, &facts); err != nil {
		t.Fatalf("count the facts: %v", err)
	}
	if nodes != 0 || facts != 0 {
		t.Errorf("a server that forgets the node gets %d nodes and %d facts from the fixture, want none", nodes, facts)
	}
	for _, next := range []struct {
		id, columns, values, body string
		want                      bool
	}{
		{"0a000000-0000-4000-8000-000000000002", "", "", "Here.", true},
		{"0a000000-0000-4000-8000-000000000003", ", node_kind", ", null", "Here.", false},
		{"0a000000-0000-4000-8000-000000000004", "", "", "What is node_kind?", true},
	} {
		if _, err := tx.Exec(t.Context(), `insert into comments (id, issue_key, author, body`+next.columns+`)
			values ($1, 'HAND-1', '{"kind":"user","id":"alice"}', '`+next.body+`'`+next.values+`)`, next.id); err != nil {
			t.Fatalf("insert a later comment of the transaction: %v", err)
		}
		var given bool
		if err := tx.QueryRow(t.Context(), `select exists (select from graph_nodes where kind = 'comment' and id = $1)`, next.id).Scan(&given); err != nil {
			t.Fatalf("look for the node of the later comment: %v", err)
		}
		if given != next.want {
			t.Errorf("a later comment %q of the transaction whose statement names the columns body%s has a node: %t, want %t", next.body, next.columns, given, next.want)
		}
	}
}

func TestADocumentMovedByHandTakesItsItemsAlong(t *testing.T) {
	t.Parallel()
	database := openHandWritten(t)
	if _, err := database.Pool.Exec(t.Context(), `
		with document as (insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('HAND-1', 'HAND', 'before', 'before.md', 'doc', '{"kind":"user","id":"alice"}') returning id)
		insert into comments (id, issue_key, author, body, anchor)
		select $1, 'HAND-1', '{"kind":"user","id":"alice"}', 'Here.', jsonb_build_object('artifact_id', id) from document`, handID); err != nil {
		t.Fatalf("insert a document and a comment that quotes it: %v", err)
	}
	facts.ExecItems(t, database.Pool, `update artifacts set slug = 'after' where slug = 'before'`)
	var quoted string
	if err := database.Pool.QueryRow(t.Context(), `
		select to_id from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'anchored_to'`, handID).Scan(&quoted); err != nil || quoted != "HAND-1/after" {
		t.Errorf("the comment quotes %q, %v, want HAND-1/after", quoted, err)
	}
}

func TestAHandWrittenRowsTriggerAddsNothingToARowOfTheServer(t *testing.T) {
	t.Parallel()
	database := openHandWritten(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	issue := "HAND-1"
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issue))
	if err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	_, opened, err := asks.Open(ctx, asks.NewUnsent(writes, text.Origins{}), lock, asks.New{
		ID: handID, At: handAt, IssueKey: &issue, Author: handSession, Kind: "question", Question: "Which one?", Urgency: "med",
		Block: &asks.Block{ID: "q1", Document: model.AskBlockArtifact{ID: handSpec, Slug: "spec"}},
	})
	if err != nil {
		t.Fatalf("open the question: %v", err)
	}
	var event int64
	if err := writes.Queue(func(b *store.WriteBatch) error {
		return opened.Append(b, events.NewBroker(), func(written model.Event) { event = written.ID })
	}); err != nil {
		t.Fatalf("queue the event: %v", err)
	}
	if err := writes.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select kind || ' ' || to_kind || ' ' || to_id || ' ' || source_event::text from graph_tuples where from_kind = 'ask' and from_id = $1 order by 1`, handID)
	if err != nil {
		t.Fatalf("read the facts: %v", err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the facts: %v", err)
	}
	var want []string
	for _, fact := range []string{
		"anchored_to artifact HAND-1/spec", "authored_by session s-worker", "followed_by session s-worker", "part_of artifact HAND-1/spec",
		"project value HAND", "state value live", "visibility value project",
	} {
		want = append(want, fact+" "+encoded(t, event))
	}
	if !slices.Equal(facts, want) {
		t.Errorf("a question that the server opened has the facts\n%q, want each once and from its event\n%q", facts, want)
	}
}

func openHandWrittenQuestion(t *testing.T) *store.Store {
	t.Helper()
	database := openHandWritten(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into asks (id, artifact_id, author, question, created_at) values ($1, $2, $3, 'Which one?', $4)`,
		handID, handNotes, encoded(t, handPerson), handAt); err != nil {
		t.Fatalf("insert the question: %v", err)
	}
	return database
}

func currentFacts(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' ', kind, to_kind, to_id) from (
			select distinct on (kind, to_kind, case when to_kind = 'value' then '' else to_id end) * from graph_tuples
			where from_kind = 'ask' and from_id = $1
			order by kind, to_kind, case when to_kind = 'value' then '' else to_id end, seq desc) newest
		where asserted order by 1`, handID)
	if err != nil {
		t.Fatalf("read the current facts: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the current facts: %v", err)
	}
	return held
}

func rowOfTheQuestion(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(author, created_at, state, answer, resolution, artifact_id)::text from asks where id = $1`, handID).Scan(&row); err != nil {
		t.Fatalf("read the question: %v", err)
	}
	return row
}

func TestAHandWrittenRowSettledByHandHasTheFactsOfTheServer(t *testing.T) {
	t.Parallel()
	byHand, byServer := openHandWrittenQuestion(t), openHandWrittenQuestion(t)
	first := model.AskAnswer{User: "Carol", Selected: []string{"Yes"}, Text: new("Now."), At: handEndedAt}
	second := model.AskAnswer{User: "dave", Selected: []string{}, At: handEndedAt.Add(time.Hour)}
	resolution := model.AskResolution{Kind: "resolved", Reason: "Settled.", Actor: handPerson, At: handEndedAt}
	for _, step := range []struct {
		state      string
		answer     *model.AskAnswer
		resolution *model.AskResolution
	}{{asks.StateAnswered, &first, nil}, {asks.StateAnswered, &second, nil}, {asks.StateOpen, nil, nil}, {asks.StateResolved, nil, &resolution}} {
		var answer, resolved any
		if step.answer != nil {
			answer = step.answer
		}
		if step.resolution != nil {
			resolved = encoded(t, step.resolution)
		}
		facts.Settle(t, byHand.Pool, handID, step.state, answer, resolved)
		change := asks.Recorded(step.state, step.answer, step.resolution)
		change.Who, change.At = handPerson, handEndedAt
		if err := pgx.BeginFunc(t.Context(), byServer.Pool, func(tx pgx.Tx) error {
			_, err := asks.SettleAtOnce(t.Context(), tx, handID, change)
			return err
		}); err != nil {
			t.Fatalf("the server settles the question as %s: %v", step.state, err)
		}
		if got, want := currentFacts(t, byHand), currentFacts(t, byServer); !slices.Equal(got, want) {
			t.Errorf("settled by hand as %s the question has the facts\n%q, want those of the server\n%q", step.state, got, want)
		}
		if got, want := rowOfTheQuestion(t, byHand), rowOfTheQuestion(t, byServer); got != want {
			t.Errorf("settled by hand as %s the row is %s, want that of the server %s", step.state, got, want)
		}
	}
}

func TestAHandWrittenRowChangedByHandIsAsIfInsertedSo(t *testing.T) {
	t.Parallel()
	changed, inserted := openHandWrittenQuestion(t), openHandWritten(t)
	facts.SetAuthor(t, changed.Pool, "ask", handID, handSession)
	answer := encoded(t, model.AskAnswer{User: "Carol", Selected: []string{"Yes"}, At: handEndedAt.Add(time.Hour)})
	facts.ExecItems(t, changed.Pool, `update asks set created_at = $2, artifact_id = $3, state = 'answered', answer = $4 where id = $1`,
		handID, handEndedAt, handUpload, answer)
	if _, err := inserted.Pool.Exec(t.Context(), `
		insert into asks (id, artifact_id, author, question, created_at, state, answer) values ($1, $2, $3, 'Which one?', $4, 'answered', $5)`,
		handID, handUpload, encoded(t, handSession), handEndedAt, answer); err != nil {
		t.Fatalf("insert the question: %v", err)
	}
	of := func(graph []string) []string {
		return slices.DeleteFunc(graph, func(row string) bool {
			return !slices.Contains([]string{`["node", "ask"`, `["fact", "ask"`}, row[:min(len(row), 14)])
		})
	}
	requireSameGraph(t, of(graphOf(t, changed)), of(graphOf(t, inserted)))
	if got, want := rowOfTheQuestion(t, changed), rowOfTheQuestion(t, inserted); got != want {
		t.Errorf("the changed row is %s, want %s", got, want)
	}
}

func TestAHandWrittenRowIsFollowedAndUnfollowed(t *testing.T) {
	t.Parallel()
	database := openHandWrittenQuestion(t)
	follows := func() (rows int, stated bool) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from ask_followers where ask_id = $1 and session_id = 's-reader'`, handID).Scan(&rows); err != nil {
			t.Fatalf("count the followers: %v", err)
		}
		return rows, slices.Contains(currentFacts(t, database), "followed_by session s-reader")
	}
	facts.FollowAsk(t, database.Pool, handID, "s-reader")
	if rows, stated := follows(); rows != 1 || !stated {
		t.Errorf("a session that follows has %d rows and the graph says so: %t, want 1 and true", rows, stated)
	}
	facts.UnfollowAsk(t, database.Pool, handID, "s-reader")
	if rows, stated := follows(); rows != 0 || stated {
		t.Errorf("a session that follows no more has %d rows and the graph says so: %t, want 0 and false", rows, stated)
	}
}

func TestAHandWrittenRowMayDifferOnceATestAsksForIt(t *testing.T) {
	t.Parallel()
	database := openHandWrittenQuestion(t)
	facts.LetRowsDiffer(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), `update asks set created_at = now() where id = $1`, handID); err != nil {
		t.Errorf("change the time of the row alone: %v", err)
	}
	var kind *string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body) values ('HAND-1', '{"kind":"user","id":"alice"}', 'Here.') returning node_kind`).Scan(&kind); err != nil {
		t.Fatalf("insert a comment without its node: %v", err)
	}
	if kind != nil {
		t.Errorf("the comment names a node of kind %s, want none", *kind)
	}
}
