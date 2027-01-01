package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type answerTexts struct{ answer, resolution string }

func answerOfRowAndGraph(t *testing.T, q store.Queryer, id string) (row, graph answerTexts) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select coalesce(k.answer::text, 'none'), coalesce(k.resolution::text, 'none'),
		       coalesce(v.answer::text, 'none'), coalesce(v.resolution::text, 'none')
		from asks k join ask_answers v on v.ask_id = k.id
		where k.id = $1::uuid`, id).Scan(&row.answer, &row.resolution, &graph.answer, &graph.resolution); err != nil {
		t.Fatalf("read the answer of ask %s from its row and from the graph: %v", id, err)
	}
	return row, graph
}

func requireAnswerOfGraph(t *testing.T, database *store.Store, id string) {
	t.Helper()
	if row, graph := answerOfRowAndGraph(t, database.Pool, id); graph != row {
		t.Errorf("ask_answers gives ask %s\n%+v\nand its row holds\n%+v", id, graph, row)
	}
}

func TestOneSourceFactsAskAnswersKeepEachMemberOfTheRow(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	at := time.Date(2026, 12, 30, 10, 11, 12, 123456789, time.UTC)
	whole := at.Truncate(time.Second)
	act := &model.ActorAct{
		Session: "ses_helper", SessionProven: true, TokenID: "tok-1", TokenName: "laptop",
		Scopes: []string{"asks:write", "asks:answer"}, Agent: model.ActAgentCommandBar, Run: "run-1",
	}
	given := func(selected []string, words *string, at time.Time, act *model.ActorAct) model.AskAnswer {
		return model.AskAnswer{User: alice.ID, Selected: selected, Text: words, At: at, Act: act}
	}
	again := func(answer model.AskAnswer, replaced time.Time) Ending {
		return NowReanswered(answer, alice, nil, Given{User: alice.ID, At: replaced})
	}
	leaving := removed()
	leaving.from, leaving.change.KeepAnswer = StateAnswered, false
	declined := Resolution(model.AskResolutionDeclined, "Not <now> & \"never\".", alice, at)

	answeredAsk := seedAsk(t, database, blockQuestion(seedDocument(t, database, "spec")))
	declinedAsk := seedAsk(t, database, question("Who declines?"))
	requireAnswerOfGraph(t, database, answeredAsk)
	for _, step := range []struct {
		name, ask  string
		ending     Ending
		answer     string
		resolution string
	}{
		{"options in the order given", answeredAsk, NowAnswered(given([]string{"Yes", "No", "Maybe"}, nil, at, nil), alice, nil),
			`{"at":"2026-12-30T10:11:12.123456789Z","selected":["Yes","No","Maybe"],"text":null,"user":"alice"}`, "none"},
		{"words alone, on the whole second, by an agent", answeredAsk, again(given(nil, new("A <b> & \"c\"\n\u00e9"), whole, act), at),
			`{"act":{"agent":"command-bar","run":"run-1","scopes":["asks:write","asks:answer"],"session":"ses_helper","session_proven":true,"token_id":"tok-1","token_name":"laptop"},` +
				`"at":"2026-12-30T10:11:12Z","selected":[],"text":"A <b> & \"c\"\n\u00e9","user":"alice"}`, "none"},
		{"empty words, without the agent", answeredAsk, again(given([]string{"No"}, new(""), at.Add(100), nil), whole),
			`{"at":"2026-12-30T10:11:12.123456889Z","selected":["No"],"text":"","user":"alice"}`, "none"},
		{"a block that left", answeredAsk, leaving, "none",
			`{"actor":{"id":"alice","kind":"user"},"at":"2026-11-15T00:00:00Z","kind":"retracted","reason":"The block left."}`},
		{"a block that came back with its answer", answeredAsk, NowRestored(alice, at),
			`{"at":"2026-12-30T10:11:12.123456889Z","selected":["No"],"text":"","user":"alice"}`, "none"},
		{"a decline with the words of Dispatch", declinedAsk, NowResolved(declined), "none",
			fmt.Sprintf(`{"actor":{"id":"alice","kind":"user"},"at":"2026-12-30T10:11:12.123456789Z","dispatch_words":%q,"kind":"declined","reason":"Not <now> & \"never\"."}`, model.DeclineDispatchWords)},
	} {
		settleAsk(t, database, step.ask, step.ending)
		requireAnswerOfGraph(t, database, step.ask)
		_, graph := answerOfRowAndGraph(t, database.Pool, step.ask)
		if got, want := canonical(t, graph.answer), canonical(t, step.answer); got != want {
			t.Errorf("%s: the answer is\n%s\nwant\n%s", step.name, got, want)
		}
		if got, want := canonical(t, graph.resolution), canonical(t, step.resolution); got != want {
			t.Errorf("%s: the resolution is\n%s\nwant\n%s", step.name, got, want)
		}
	}

	atOnce := seedAsk(t, database, question("Who answers at once?"))
	for _, change := range []Change{
		by(Answered(given([]string{"No", "Yes"}, new("At once."), at, act)), alice, at), by(Reopened(), alice, at),
	} {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := SettleAtOnce(ctx, tx, atOnce, change)
			return err
		}); err != nil {
			t.Fatalf("settle ask %s at once: %v", atOnce, err)
		}
		requireAnswerOfGraph(t, database, atOnce)
	}
}

func canonical(t *testing.T, text string) string {
	t.Helper()
	if text == "none" {
		return text
	}
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", text, err)
	}
	return string(encoded)
}

func TestOneSourceFactsAskAnswersFollowTheGraphWhereTheRowDiffers(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	answeredAsk, resolvedAsk := seedAsk(t, database, question("Who follows?")), seedAsk(t, database, question("Who else?"))
	settleAsk(t, database, answeredAsk, NowAnswered(model.AskAnswer{
		User: alice.ID, Selected: []string{"Yes"}, Text: new("The crew."), At: followLockAt, Act: &model.ActorAct{Session: "ses_helper"},
	}, alice, nil))
	settleAsk(t, database, resolvedAsk, withdrawn())
	const (
		withoutNode = "00000000-0000-4000-8000-000000000001"
		insert      = `insert into asks (id, issue_key, author, question, state, answer) values ($1::text::uuid, 'FLOCK-1', '{"kind":"user","id":"alice"}', 'Who?', 'answered', '{"user":"alice","selected":[],"text":null,"at":"2026-11-15T00:00:00Z"}')`
		deleteNode  = `
			with unnamed as (update asks set node_kind = null, node_address = null where id = $1::text::uuid),
			     unfollowed as (delete from ask_followers where ask_id = $1::text::uuid)
			delete from graph_nodes where kind = 'ask' and id = $1::text`
	)
	ended := func(kind string) string {
		return `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, false
			from graph_tuples where from_kind = 'ask' and from_id = $1::text and kind = '` + kind + `'`
	}
	for _, change := range []struct{ name, ask, statement, answer string }{
		{"no node", withoutNode, insert, "none"},
		{"the node of an answered question deleted", answeredAsk, deleteNode, "none"},
		{"the node of a resolved question deleted", resolvedAsk, deleteNode, "none"},
		{"the state of an answered question ended", answeredAsk, ended(graphstore.TupleAnswerState), "none"},
		{"the state of a resolved question ended", resolvedAsk, ended(graphstore.TupleAnswerState), "none"},
		{"the resolution ended", resolvedAsk, ended(graphstore.TupleResolution), "none"},
		{"the words ended", answeredAsk, ended(graphstore.TupleAnswer),
			`{"act":{"session":"ses_helper"},"at":"2026-11-15T00:00:00Z","selected":["Yes"],"text":null,"user":"alice"}`},
		{"the options ended", answeredAsk, ended(graphstore.TupleSelected),
			`{"act":{"session":"ses_helper"},"at":"2026-11-15T00:00:00Z","selected":null,"text":"The crew.","user":"alice"}`},
		{"the time ended", answeredAsk, ended(graphstore.TupleAnsweredAt),
			`{"act":{"session":"ses_helper"},"at":null,"selected":["Yes"],"text":"The crew.","user":"alice"}`},
		{"the agent ended", answeredAsk, ended(graphstore.TupleAnswerAct),
			`{"at":"2026-11-15T00:00:00Z","selected":["Yes"],"text":"The crew.","user":"alice"}`},
		{"the person ended", answeredAsk, ended(graphstore.TupleAnsweredBy),
			`{"act":{"session":"ses_helper"},"at":"2026-11-15T00:00:00Z","selected":["Yes"],"text":"The crew.","user":null}`},
	} {
		t.Run(change.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			facts.LetRowsDiffer(t, tx)
			if changed, err := tx.Exec(ctx, change.statement, change.ask); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("%d rows changed, %v", changed.RowsAffected(), err)
			}
			row, graph := answerOfRowAndGraph(t, tx, change.ask)
			if canonical(t, graph.answer) != change.answer || graph.resolution != "none" || graph == row {
				t.Errorf("ask_answers gives\n%+v\nwant the answer %s and no resolution, and the row holds\n%+v", graph, change.answer, row)
			}
		})
	}
	requireAnswerOfGraph(t, database, answeredAsk)
	requireAnswerOfGraph(t, database, resolvedAsk)
}

func requireReadByID(t testing.TB, subject string, plan json.RawMessage, relations ...string) {
	t.Helper()
	for _, relation := range relations {
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
			t.Errorf("%s reads all of %s through %s:\n%s", subject, relation, strings.Join(unkeyed, ", "), explaintest.Outline(t, plan))
		}
		reads := 0
		for _, scan := range explaintest.IndexScans(t, plan) {
			if !strings.HasPrefix(scan.Index, relation) {
				continue
			}
			reads++
			if !strings.Contains(scan.Cond, "id = ") {
				t.Errorf("%s reads %s on %q, which names no question and no session:\n%s", subject, scan, scan.Cond, explaintest.Outline(t, plan))
			}
		}
		if reads == 0 {
			t.Errorf("%s reads no index of %s:\n%s", subject, relation, explaintest.Outline(t, plan))
		}
	}
}

func TestOneSourceFactsAskAnswersReadTheGraphByTheQuestion(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	for _, statement := range []string{
		`alter table asks set (autovacuum_enabled = false)`,
		`alter table graph_nodes set (autovacuum_enabled = false)`,
		`alter table graph_tuples set (autovacuum_enabled = false)`,
		`insert into asks (issue_key, author, question, state, answer)
		 select 'FLOCK-1', '{"kind":"user","id":"alice"}', 'question ' || n, 'answered',
		        '{"user":"alice","selected":[],"text":"The crew.","at":"2026-12-30T10:11:12Z"}'
		 from generate_series(1, 500) n`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var ids []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(id::text) from (select id from asks where question like 'question %' order by question limit 20) k`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	noIndex := []string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off", "set local enable_bitmapscan = off"}
	for _, statistics := range []string{"stale", "fresh"} {
		if statistics == "fresh" {
			if _, err := connection.Exec(ctx, `analyze asks, graph_nodes, graph_tuples`); err != nil {
				t.Fatalf("analyze: %v", err)
			}
		}
		for _, read := range []struct {
			name, where, parameter, literal string
			argument                        any
		}{
			{"one", `$1::text::uuid`, "text", "'" + ids[0] + "'", ids[0]},
			{"list", `any($1::text[]::uuid[])`, "text[]", "'{" + strings.Join(ids, ",") + "}'", ids},
		} {
			statement := `select ask_id, answer, resolution from ask_answers where ask_id = ` + read.where
			for mode, plan := range map[string]json.RawMessage{
				"custom":  explaintest.AnalyzedPlanUnder(t, ctx, connection, statement, nil, read.argument),
				"generic": explaintest.AnalyzedGenericPlan(t, ctx, connection, "ask_answers_"+read.name, statement, []string{read.parameter}, []string{read.literal}),
			} {
				subject := fmt.Sprintf("the %s plan for %s under %s statistics", mode, read.name, statistics)
				requireReadByID(t, subject, plan, "graph_nodes", "graph_tuples")
				explaintest.LogPlan(t, subject, plan)
			}
			control := explaintest.AnalyzedPlanUnder(t, ctx, connection, statement, noIndex, read.argument)
			explaintest.RequireControlFails(t, "the read of "+read.name, "without its indexes", "a read by the question from a read of the whole table", control, func(t testing.TB) {
				requireReadByID(t, "the control", control, "graph_nodes", "graph_tuples")
			})
		}
	}
}
