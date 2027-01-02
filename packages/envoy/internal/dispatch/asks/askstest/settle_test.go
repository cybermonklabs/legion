package askstest_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/askstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	handID    = "0a000000-0000-4000-8000-000000000001"
	handNotes = "0a000000-0000-4000-8000-0000000000d2"
)

var (
	handAt      = time.Date(2026, 3, 1, 9, 30, 0, 120_000_000, time.UTC)
	handEndedAt = time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	handPerson  = model.Actor{Kind: "user", ID: "Alice"}
)

func encoded(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	return string(text)
}

func openHandWrittenQuestion(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('HAND', 'Rows by hand', 'alice');
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
			values ('`+handNotes+`', 'HAND', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}', '2026-02-01Z');
	`); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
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

func theQuestion(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(t.Context(), `
		select jsonb_build_array(a.author, a.created_at, a.state, v.answer, v.resolution, a.artifact_id)::text
		from asks a join ask_answers v on v.ask_id = a.id where a.id = $1`, handID).Scan(&row); err != nil {
		t.Fatalf("read the question: %v", err)
	}
	return row
}

func TestAHandWrittenRowSettledByHandHasTheFactsOfSettleAtOnce(t *testing.T) {
	t.Parallel()
	byHand, atOnce := openHandWrittenQuestion(t), openHandWrittenQuestion(t)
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
		change := asks.Change{State: step.state, Answer: step.answer, Resolution: step.resolution}
		change.Who, change.At = handPerson, handEndedAt
		if err := pgx.BeginFunc(t.Context(), atOnce.Pool, func(tx pgx.Tx) error {
			_, err := askstest.SettleAtOnce(t.Context(), tx, handID, change)
			return err
		}); err != nil {
			t.Fatalf("SettleAtOnce settles the question as %s: %v", step.state, err)
		}
		if got, want := currentFacts(t, byHand), currentFacts(t, atOnce); !slices.Equal(got, want) {
			t.Errorf("settled by hand as %s the question has the facts\n%q, want those of SettleAtOnce\n%q", step.state, got, want)
		}
		if got, want := theQuestion(t, byHand), theQuestion(t, atOnce); got != want {
			t.Errorf("settled by hand as %s the question is %s, want that of SettleAtOnce %s", step.state, got, want)
		}
	}
}

func TestAChangeByHandKeepsTheAnswerThatTheGraphAloneHolds(t *testing.T) {
	t.Parallel()
	database := openHandWrittenQuestion(t)
	change := asks.Answered(model.AskAnswer{User: "carol", Selected: []string{"Yes"}, Text: new("Now."), At: handEndedAt})
	change.Who, change.At = handPerson, handEndedAt
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := askstest.SettleAtOnce(t.Context(), tx, handID, change)
		return err
	}); err != nil {
		t.Fatalf("the server answers the question: %v", err)
	}
	before := currentFacts(t, database)
	facts.ExecItems(t, database.Pool, `update asks set created_at = $2 where id = $1`, handID, handEndedAt.Add(-time.Hour))
	if after := currentFacts(t, database); !slices.Equal(after, before) {
		t.Errorf("after a change of the time by hand the question has the facts\n%q, want those of before\n%q", after, before)
	}
}
