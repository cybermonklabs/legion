//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	askOpened, askEdited, askHandedBack   = "ask.opened", "ask.edited", "ask.handed_back"
	askAnswered, askReplied, askWaitedFor = "ask.answered", "comment.created", "workflow.wait.declared"
	askAnsweredBySession                  = "ask.answered by a session"
	askAnsweredByAnother                  = "ask.answered by another person"
	askWaitedForOnTheFirstRevision        = "workflow.wait.declared on the first revision, as an import does"
	askWaitedForPastTheDeadline           = "workflow.wait.declared with a deadline that has passed"
	askWaitedForUntilTomorrow             = "workflow.wait.declared with a deadline to come"
	askResolvedBySession                  = "ask.resolved by a session"
	noEvent                               = -1
)

var questionHistories = []struct {
	events                   []string
	revision, answer         int
	wait, waitedOn, decision int
	current                  bool
}{
	{events: []string{askOpened}, revision: 0, answer: noEvent, wait: noEvent},
	{events: []string{askOpened, askEdited}, revision: 1, answer: noEvent, wait: noEvent},
	{events: []string{askOpened, askHandedBack}, revision: 1, answer: noEvent, wait: noEvent},
	{events: []string{askOpened, askOpened}, revision: 1, answer: noEvent, wait: noEvent},
	{events: []string{askOpened, askAnswered}, revision: 0, answer: 1, wait: noEvent},
	{events: []string{askOpened, askAnswered, askAnswered, askAnswered}, revision: 0, answer: 2, wait: noEvent},
	{events: []string{askOpened, askAnsweredBySession, askAnsweredByAnother, askAnswered}, revision: 0, answer: 3, wait: noEvent},
	{events: []string{askOpened, askEdited, askWaitedFor, askAnswered}, revision: 1, answer: 3, wait: 2, waitedOn: 1, decision: 3, current: true},
	{events: []string{askOpened, askWaitedFor, askAnswered, askAnsweredBySession, askAnsweredByAnother}, revision: 0, answer: 2, wait: 1, waitedOn: 0, decision: 2, current: true},
	{events: []string{askOpened, askWaitedFor, askReplied}, revision: 0, answer: noEvent, wait: 1, waitedOn: 0, decision: 2, current: true},
	{events: []string{askOpened, askReplied, askEdited, askWaitedFor}, revision: 2, answer: noEvent, wait: 3, waitedOn: 2, decision: noEvent, current: true},
	{events: []string{askOpened, askWaitedFor, askEdited}, revision: 2, answer: noEvent, wait: 1, waitedOn: 0, decision: noEvent},
	{events: []string{askOpened, askWaitedFor, askHandedBack}, revision: 2, answer: noEvent, wait: 1, waitedOn: 0, decision: noEvent},
	{events: []string{askOpened, askWaitedFor, askEdited, askAnswered}, revision: 2, answer: 3, wait: 1, waitedOn: 0, decision: noEvent},
	{events: []string{askOpened, askWaitedFor, askEdited, askAnswered, askEdited}, revision: 4, answer: 3, wait: 1, waitedOn: 0, decision: noEvent},
	{events: []string{askOpened, askWaitedFor, askResolvedBySession}, revision: 0, answer: noEvent, wait: 1, waitedOn: 0, decision: noEvent, current: true},
	{events: []string{askOpened, askWaitedForUntilTomorrow, askAnswered, askReplied}, revision: 0, answer: 2, wait: 1, waitedOn: 0, decision: 2, current: true},
	{events: []string{askOpened, askWaitedForUntilTomorrow, askReplied, askAnswered}, revision: 0, answer: 3, wait: 1, waitedOn: 0, decision: 2, current: true},
	{events: []string{askOpened, askWaitedForPastTheDeadline, askReplied}, revision: 0, answer: noEvent, wait: 1, waitedOn: 0, decision: noEvent, current: true},
	{events: []string{askOpened, askWaitedFor, askEdited, askReplied}, revision: 2, answer: noEvent, wait: 1, waitedOn: 0, decision: noEvent},
	{events: []string{askOpened, askEdited, askWaitedFor, askWaitedForOnTheFirstRevision, askAnswered}, revision: 1, answer: 4, wait: 2, waitedOn: 1, decision: noEvent},
	{events: []string{askOpened, askEdited, askWaitedFor, askWaitedForOnTheFirstRevision, askReplied}, revision: 1, answer: noEvent, wait: 2, waitedOn: 1, decision: noEvent},
	{events: []string{askOpened, askAnswered, askHandedBack, askWaitedFor}, revision: 2, answer: noEvent, wait: 3, waitedOn: 2, decision: noEvent, current: true},
}

type seededQuestions struct {
	asks, events, waits [][]any
	wantAsks, wantWaits []string
	someAsk, someWait   string
	nextSeq             int
}

func questionText(id string, revision, opened, answered any) string {
	return fmt.Sprintf("ask %s: revision %v, opened at %v, answered at %v", id, revision, opened, answered)
}

func waitText(id string, revision, current, decided any) string {
	return fmt.Sprintf("wait %s: on revision %v, current %v, decided at %v", id, revision, current, decided)
}

func questionsOf(issue string, count int, now time.Time) seededQuestions {
	session, person := map[string]string{"kind": "session", "id": "worker"}, map[string]string{"kind": "user", "id": "alice"}
	replaced := map[string]any{"user": "alice", "at": "2026-12-31T00:00:00Z", "text": "That one."}
	given := map[string]any{"user": "alice", "at": "2027-01-01T00:00:00Z", "text": "This one."}
	seeded := seededQuestions{nextSeq: 1}
	for n := range count {
		history, first := questionHistories[n%len(questionHistories)], seeded.nextSeq
		at := func(place int) any {
			if place == noEvent {
				return "none"
			}
			return first + place
		}
		ask, wait, imported := uuid.NewString(), uuid.NewString(), ""
		state, answer := "open", any(nil)
		if history.answer != noEvent {
			state, answer = "answered", given
		}
		if history.answer == 1 {
			seeded.someAsk = ask
		}
		seeded.asks = append(seeded.asks, []any{ask, issue, "LEG", session, "Which one?", state, answer, now.Add(time.Duration(n) * time.Minute)})
		for place, kind := range history.events {
			actor, payload := session, map[string]any{"id": ask}
			switch kind {
			case askAnswered:
				actor, payload["answer"] = person, given
				if place < history.answer {
					payload["answer"] = replaced
				}
			case askAnsweredBySession:
				kind, actor, payload["answer"] = askAnswered, map[string]string{"kind": "session", "id": "alice"}, given
			case askAnsweredByAnother:
				kind, actor, payload["answer"] = askAnswered, map[string]string{"kind": "user", "id": "bob"}, given
			case askReplied:
				actor, payload = person, map[string]any{"ask_id": ask, "ask_waiting_on": "agent"}
			case askResolvedBySession:
				kind = "ask.resolved"
			case askWaitedFor, askWaitedForPastTheDeadline, askWaitedForUntilTomorrow:
				payload = map[string]any{"wait_id": wait}
				switch kind {
				case askWaitedForPastTheDeadline:
					payload["deadline"] = now.Add(-time.Hour)
				case askWaitedForUntilTomorrow:
					payload["deadline"] = now.Add(24 * time.Hour)
				}
				kind = askWaitedFor
				seeded.waits = append(seeded.waits, []any{issue, wait, ask, first + history.waitedOn, first + place})
			case askWaitedForOnTheFirstRevision:
				imported = uuid.NewString()
				kind, payload = askWaitedFor, map[string]any{"wait_id": imported}
				seeded.waits = append(seeded.waits, []any{issue, imported, ask, first, first + place})
			}
			seeded.events = append(seeded.events, []any{issue, first + place, kind, actor, payload, false, now})
		}
		seeded.wantAsks = append(seeded.wantAsks, questionText(ask, first+history.revision, first, at(history.answer)))
		if history.wait != noEvent {
			seeded.someWait = wait
			seeded.wantWaits = append(seeded.wantWaits, waitText(wait, first+history.waitedOn, history.current, at(history.decision)))
		}
		if imported != "" {
			seeded.wantWaits = append(seeded.wantWaits, waitText(imported, first, false, "none"))
		}
		seeded.nextSeq += len(history.events)
	}
	return seeded
}

func TestTheWorkflowReadOfALongIssueFindsAQuestionsEventsByItsId(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	issues := storetest.SeedIssues(t, pool, "LEG", "acme/legion", 3)
	issue, short, elsewhere := issues[0], issues[1], issues[2]
	const asks, log, mostRows = 276, 200_000, 20
	now := time.Now()
	long, brief := questionsOf(issue, asks, now), questionsOf(short, 2*len(questionHistories), now)
	onElsewhere := func(after int) (events [][]any) {
		for _, event := range long.events[:len(brief.events)/2] {
			event = slices.Clone(event)
			event[0], event[1] = elsewhere, event[1].(int)+after
			events = append(events, event)
		}
		return events
	}
	if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"asks"}, []string{"id", "issue_key", "project_key", "author", "question", "state", "answer", "created_at"},
			pgx.CopyFromRows(append(long.asks, brief.asks...))); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, []string{"issue_key", "seq", "type", "actor", "payload", "notify", "created_at"},
			pgx.CopyFromRows(slices.Concat(onElsewhere(log), long.events, brief.events, onElsewhere(2*log)))); err != nil {
			return err
		}
		for _, wait := range append(long.waits, brief.waits...) {
			if _, err := tx.Exec(ctx, `insert into workflow_people_waits (issue_key, id, ask_id, ask_revision, declaration_event)
				select $1, $2, $3, $4, id from events where issue_key = $1 and seq = $5`, wait...); err != nil {
				return err
			}
		}
		const logOf = `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select $1, $2::int + n, coalesce(word.type, 'workflow.task.changed'), coalesce(word.actor, '{"kind":"session","id":"worker"}'),
			       coalesce(word.payload || jsonb_build_object(coalesce(word.key, ''), md5('other ' || n)::uuid), '{}'), false, now()
			from generate_series(1, $3::int) n
			left join (values
				(0, 0, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb, 'ask_id', '{"ask_waiting_on":"agent"}'::jsonb),
				(1, 1, 'ask.answered', '{"kind":"user","id":"alice"}', 'id', '{"answer":{"user":"alice"}}'),
				(2, 5, 'ask.edited', '{"kind":"session","id":"worker"}', 'id', '{}')
			) word (first, last, type, actor, key, payload) on n % 20 between word.first and word.last`
		if _, err := tx.Exec(ctx, logOf, issue, long.nextSeq, log); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, logOf, elsewhere, long.nextSeq, log/5)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze events, asks, workflow_people_waits`); err != nil {
		t.Fatal(err)
	}

	sent := func(read func(q *explaintest.RecordedTx) error) *explaintest.RecordedTx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		q := &explaintest.RecordedTx{Tx: tx}
		if err := read(q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	requireFew := func(t testing.TB, name string, plan json.RawMessage, items int) {
		t.Helper()
		var read float64
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "events" {
				read += scan.RowsRead
			}
		}
		if limit := float64(mostRows * items); read > limit {
			t.Errorf("%s read %.0f rows and index entries of events for %d questions or waits, want at most %.0f:\n%s", name, read, items, limit, explaintest.Outline(t, plan))
		}
	}
	question := regexp.MustCompile(`payload ->> '(ask_)?id'::text\) = `)
	requireLookups := func(name string, statement explaintest.Statement, mode string, items int) {
		t.Helper()
		name = mode + ", " + name
		plan := explaintest.ExplainBuffered(t, ctx, pool, statement, mode, "json")
		requireFew(t, name, plan, items)
		for _, scan := range explaintest.ScanReads(t, plan) {
			node := scan.Node
			waitsOwnEvent := node.Index == "events_pkey" && (node.Alias == "origin" || node.Alias == "ack")
			if scan.Relation == "events" && node.Type != "Bitmap Heap Scan" && !waitsOwnEvent && !question.MatchString(node.IndexCond) {
				t.Errorf("%s reads %s under the index condition `%s`, which names no question", name, node, node.IndexCond)
			}
		}
	}

	oneAsk := sent(func(q *explaintest.RecordedTx) error {
		_, err := legionkit.WorkflowAsksOf(ctx, q, issue, &long.someAsk)
		return err
	}).Sent[0]
	oneWait := sent(func(q *explaintest.RecordedTx) error {
		_, err := workflowstore.ReadWorkflowWait(ctx, q, issue, long.someWait)
		return err
	}).Sent[0]
	for _, mode := range explaintest.PlanCacheModes {
		requireLookups("one question", oneAsk, mode, 1)
		requireLookups("one wait", oneWait, mode, 1)
	}
	if t.Failed() {
		return
	}

	const former, compared, fenced = "e.created_at is not null", "e.created_at > '-infinity'", "e.created_at > '-infinity' offset 0"
	with := func(ask, types, test string) explaintest.Part {
		return explaintest.Part{
			Name: "the lookup of " + types, Opens: askrows.EventsOf(ask, types), Closes: "where e.issue_key = $1",
			Text: `(select e.id, e.seq, e.issue_key, e.type, e.created_at, e.actor, e.payload from events e
				where e.payload->>'id' = ` + ask + `::text and e.type in ` + types + ` and ` + test + `) e
			`,
		}
	}
	const opened, answered, decided = "('ask.opened')", "('ask.answered')", "('ask.answered', 'ask.resolved')"
	const revised = workflowstore.WorkflowAskRevisionEventsSQL
	formerReply := explaintest.Part{
		Name: "the lookup of a reply", Opens: "w.ask_id::text and " + compared, Closes: "and e.type = 'comment.created'",
		Text: "w.ask_id::text and " + former + " ",
	}
	everyPlan, onePlan := explaintest.PlanCacheModes, []string{"force_generic_plan"}
	for _, control := range []struct {
		name, form string
		statement  explaintest.Statement
		part       explaintest.Part
		fails      []string
	}{
		{"the opening", "in its former form", oneAsk, with("a.id", opened, former), onePlan},
		{"the revision", "in its former form", oneAsk, with("a.id", revised, former), everyPlan},
		{"the answer", "in its former form", oneAsk, with("a.id", answered, former), onePlan},
		{"the answer", "with the comparison alone", oneAsk, with("a.id", answered, compared), everyPlan},
		{"a wait's later revision", "in its former form", oneWait, with("w.ask_id", revised, former), everyPlan},
		{"a person's reply", "in its former form", oneWait, formerReply, everyPlan},
		{"the opening", "with its own type alone behind the fence", oneAsk, with("a.id", opened, fenced), everyPlan},
		{"the answer", "with its own type alone behind the fence", oneAsk, with("a.id", answered, fenced), everyPlan},
		{"a wait's answer", "with its own types alone behind the fence", oneWait, with("w.ask_id", decided, fenced), everyPlan},
	} {
		before := explaintest.Statement{SQL: explaintest.Spliced(t, control.statement.SQL, control.part), Args: control.statement.Args}
		for _, mode := range control.fails {
			name := mode + ", " + control.name + " " + control.form
			plan := explaintest.ExplainBuffered(t, ctx, pool, before, mode, "json")
			explaintest.RequireControlFails(t, name, "a control", "a lookup by the question from a read of a log", plan,
				func(t testing.TB) { requireFew(t, name, plan, 1) })
		}
	}
	formerAsks := explaintest.Spliced(t, oneAsk.SQL, with("a.id", opened, former), with("a.id", revised, former), with("a.id", answered, former))
	formerWaits := explaintest.Spliced(t, oneWait.SQL, with("w.ask_id", revised, former), with("w.ask_id", decided, former), formerReply)

	sequence := func(source *workflowstore.WorkflowPeopleSource) any {
		if source == nil {
			return "none"
		}
		return source.Seq
	}
	for _, read := range []struct {
		issue string
		want  seededQuestions
	}{{issue, long}, {short, brief}} {
		var people workflowstore.WorkflowPeople
		recorded := sent(func(q *explaintest.RecordedTx) (err error) {
			people, err = workflowstore.WorkflowPeopleOf(ctx, q, read.issue, func() ([]workflowstore.WorkflowAsk, error) {
				return legionkit.WorkflowAsksOf(ctx, q, read.issue, nil)
			})
			return err
		})
		var gotAsks, gotWaits []string
		for _, ask := range people.Asks {
			gotAsks = append(gotAsks, questionText(ask.ID, ask.Revision, sequence(ask.Opened), sequence(ask.Answered)))
		}
		for _, wait := range people.Waits {
			gotWaits = append(gotWaits, waitText(wait.ID, wait.AskRevision, wait.Current, sequence(wait.Answered)))
		}
		if got, want := append(gotAsks, gotWaits...), append(read.want.wantAsks, read.want.wantWaits...); !slices.Equal(got, want) {
			t.Errorf("%s, in this order:\n%s\nwant:\n%s", read.issue, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, whole := range []struct {
			name, now, former string
			items             int
		}{
			{"every question", oneAsk.SQL, formerAsks, len(read.want.wantAsks)},
			{"every wait", oneWait.SQL, formerWaits, len(read.want.wantWaits)},
		} {
			statement := recorded.Holding(t, whole.now)
			if read.issue == issue {
				for _, mode := range explaintest.PlanCacheModes {
					requireLookups(whole.name, statement, mode, whole.items)
				}
				continue
			}
			rowsOf := func(sql string) (rows string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select json_agg(r)::text from (`+sql+`) r`, statement.Args...).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			if got, want := rowsOf(whole.now), rowsOf(whole.former); got != want {
				t.Errorf("%s of a short log:\n%s\nin the former form:\n%s", whole.name, got, want)
			}
		}
	}
}
