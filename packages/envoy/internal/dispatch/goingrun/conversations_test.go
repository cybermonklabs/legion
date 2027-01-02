package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestConversationsListTheOwnersNewestFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	if err := Stop(ctx, pool, first.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	followUp, err := createRun(ctx, pool, "alice", &first.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := createTestRun(t, pool, "alice")
	createTestRun(t, pool, "bob")
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '3 hours', finished_at = now() - interval '3 hours' where id = $1`, first.ID)
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '2 hours' where id = $1`, other.ID)
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '1 hour' where id = $1`, followUp.ID)

	listed, total, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(listed) != 2 || listed[0].ID != first.ID || listed[1].ID != other.ID {
		t.Fatalf("alice's conversations = %d %+v; want %s (its follow-up is newest), then %s", total, listed, first.ID, other.ID)
	}
	if listed[0].Turns != 2 || listed[0].Latest.ID != followUp.ID || listed[0].Words != "Pelicans in spring" ||
		!listed[0].At.Equal(listed[0].Latest.CreatedAt) {
		t.Fatalf("the first conversation = %+v; want two turns, the follow-up newest and saved last", listed[0])
	}
	if !listed[0].KeptUntil.Equal(listed[0].At.Add(kept)) {
		t.Fatalf("kept until %s; want seven days after %s", listed[0].KeptUntil, listed[0].At)
	}
	page, total, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 1, 1)
	if err != nil || total != 2 || len(page) != 1 || page[0].ID != other.ID {
		t.Fatalf("the second page of one = %d %+v, %v; want %s of two", total, page, err, other.ID)
	}
	mine, total, err := ConversationsOf(ctx, pool, atSignIn("bob"), false, 10, 0)
	if err != nil || total != 1 || len(mine) != 1 || mine[0].ID == first.ID || mine[0].ID == other.ID {
		t.Fatalf("bob's conversations = %d %+v, %v; want only his own", total, mine, err)
	}
}

func TestTheWaitingConversationsAreOneForEachWaitingPlanAndReadInTwoStatements(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	plan := func(run Run, state, rows string, issues ...string) {
		t.Helper()
		execTest(t, pool, `insert into going_plans (run_id, plan, state, step, summary, version, proposal)
			values ($1, 1, $2, 1, 's', $3, '{}')`, run.ID, state, "v-"+run.ID)
		for row, issue := range issues {
			execTest(t, pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
				values ($1, 1, $2, '{}', '{}', $3, jsonb_build_object('issue', $4::text))`, run.ID, row, rows, issue)
		}
	}
	wait := func(run Run, issues ...string) {
		t.Helper()
		plan(run, "waiting", "waiting", issues...)
		execTest(t, pool, `update going_runs set state = 'waiting' where id = $1`, run.ID)
	}
	first := createTestRun(t, pool, "alice")
	plan(first, "rejected", "skipped", "ALPHA-1")
	if err := Stop(ctx, pool, first.ID, atSignIn("alice"), "turned down by its person"); err != nil {
		t.Fatal(err)
	}
	followUp, err := createRun(ctx, pool, "alice", &first.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait(followUp, "ALPHA-1", "ALPHA-2", "ALPHA-2")
	approved := createTestRun(t, pool, "alice")
	plan(approved, "approved", "approved", "BETA-1")
	alone := createTestRun(t, pool, "alice")
	wait(alone, "GAMMA-1")
	wait(createTestRun(t, pool, "bob"), "DELTA-1")
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '1 hour' where id = $1`, alone.ID)

	recorder := &storetest.StatementRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	listed, total, err := ConversationsOf(ctx, traced, atSignIn("alice"), true, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if statements := recorder.Statements(); len(statements) != 2 {
		t.Fatalf("the waiting conversations took %d statements (%v); want two, the count and the page", len(statements), statements)
	}
	if total != 2 || len(listed) != 2 || listed[0].ID != first.ID || listed[1].ID != alone.ID {
		t.Fatalf("alice's waiting conversations = %d %+v; want %s, whose follow-up waits, then %s", total, listed, first.ID, alone.ID)
	}
	got := listed[0]
	if got.Latest.ID != followUp.ID || got.Plan == nil || !got.Plan.At.Equal(got.Latest.CreatedAt) {
		t.Fatalf("the waiting conversation = %+v, plan %+v; want the follow-up's plan, taken up when the follow-up began", got, got.Plan)
	}
	if count := *got.Plan; count.Run != followUp.ID || count.Plan != 1 || count.Version != "v-"+followUp.ID ||
		count.State != "waiting" || count.Changes != 3 || count.Waiting != 3 || count.Issues != 2 {
		t.Fatalf("the waiting plan = %+v; want the follow-up's plan 1 of 3 waiting changes on 2 issues", count)
	}
	alice := atSignIn("alice")
	credential, err := access.CredentialArgument(alice)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `select run_id from (`+WaitingPlansOf(access.ResolveArgumentSQL("$5"))+`) w order by run_id`,
		"alice", KeptSeconds(), access.AtOwnSignIn(alice), access.WriterMark(alice), credential)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	listedRuns := []string{listed[0].Plan.Run, listed[1].Plan.Run}
	slices.Sort(listedRuns)
	if !slices.Equal(waiting, listedRuns) {
		t.Fatalf("the waiting plans are of runs %v and the waiting conversations of %v; want the same runs", waiting, listedRuns)
	}
}

func TestAConversationIsKeptSevenDaysAfterItsLastSavedTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	if err := Stop(ctx, pool, run.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '8 days', finished_at = now() - interval '6 days' where id = $1`, run.ID)
	if _, err := Read(ctx, pool, run.ID, atSignIn("alice")); err != nil {
		t.Fatalf("read a run whose result was saved six days ago: %v", err)
	}
	if listed, _, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0); err != nil || len(listed) != 1 {
		t.Fatalf("list a conversation whose result was saved six days ago: %+v, %v", listed, err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ConversationOf(ctx, pool, run.ID, atSignIn("alice")); err != nil {
		t.Fatalf("the sweep removed a conversation whose result was saved six days ago: %v", err)
	}

	execTest(t, pool, `update going_runs set finished_at = now() - interval '7 days' + interval '1 minute' where id = $1`, run.ID)
	if listed, _, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0); err != nil || len(listed) != 1 {
		t.Fatalf("list a conversation whose result was saved a minute short of seven days ago: %+v, %v", listed, err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(ctx, pool, run.ID, atSignIn("alice")); err != nil {
		t.Fatalf("the sweep removed a run whose result was saved a minute short of seven days ago: %v", err)
	}

	younger := createTestRun(t, pool, "alice")
	if err := Stop(ctx, pool, younger.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `update going_runs set finished_at = now() - interval '7 days 1 minute' where id = $1`, run.ID)
	if _, err := Read(ctx, pool, run.ID, atSignIn("alice")); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read a run whose last turn was saved over seven days ago: %v; want none", err)
	}
	if listed, total, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0); err != nil || len(listed) != 1 || total != 1 || listed[0].ID != younger.ID {
		t.Fatalf("list an expired conversation beside a new one: %d %+v, %v; want only the new one", total, listed, err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from going_runs where id = $1`, run.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("runs left after the sweep: %d, %v; want none", left, err)
	}
	if listed, total, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0); err != nil || len(listed) != 1 || total != 1 || listed[0].ID != younger.ID {
		t.Fatalf("after the sweep History lists %d %+v, %v; want the new conversation", total, listed, err)
	}

	const marker = "heron-ledger-4412"
	next, err := createRun(ctx, pool, "alice", &younger.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stop(ctx, pool, next.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	facts.Exec(t, pool, `update going_runs set words = $2, created_at = now() - interval '9 days', finished_at = now() - interval '8 days' where id = $1`,
		younger.ID, "the ferry berths at the "+marker)
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if listed, total, err := ConversationsOf(ctx, pool, atSignIn("alice"), false, 10, 0); err != nil || len(listed) != 1 || total != 1 || listed[0].ID != younger.ID {
		t.Fatalf("after the sweep History lists %d %+v, %v; want the conversation whose first turn is eight days old and whose last is new", total, listed, err)
	}
	followUp, err := createRun(ctx, pool, "alice", &next.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := EarlierTurns(ctx, pool, followUp.ID, atSignIn("alice"), 8)
	if err != nil || len(turns) != 2 || turns[0].ID != younger.ID || !strings.Contains(turns[0].Words, marker) {
		t.Fatalf("a follow-up of a conversation whose first turn is eight days old and whose last is new is given the earlier turns %+v, %v; want both, the first with %q", turns, err, marker)
	}
}

// TestTheSweepLeavesAConversationWhoseRunIsAtWork: a run started eight days ago, whose plan was approved
// late, is still queued or working, and the sweep leaves its conversation. A stopped run of the same age
// is removed by the same pass.
func TestTheSweepLeavesAConversationWhoseRunIsAtWork(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	working := createTestRun(t, pool, "bob")
	claimTestRun(t, pool, "agent", working.ID)
	queued := createTestRun(t, pool, "alice")
	stopped := createTestRun(t, pool, "carol")
	if err := Stop(ctx, pool, stopped.ID, atSignIn("carol"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '8 days',
		finished_at = case when finished_at is null then null else now() - interval '8 days' end where id = any($1::uuid[])`,
		[]string{queued.ID, working.ID, stopped.ID})
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, id string
		want     int
	}{{"the queued run", queued.ID, 1}, {"the working run", working.ID, 1}, {"the stopped run", stopped.ID, 0}} {
		var left int
		if err := pool.QueryRow(ctx, `select count(*) from going_runs where id = $1`, tc.id).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != tc.want {
			t.Errorf("after the sweep, %s started eight days ago is left %d times; want %d", tc.name, left, tc.want)
		}
	}
}

func TestAConversationReadsItsTurnsWithTheirStepsAndFrames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	claimed := claimTestRun(t, pool, "worker", first.ID)
	step := NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{"secret":"model input"}`), Note: "Read FERRY-1",
		Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"FERRY-1 is open."}`)}}}
	if _, err := Step(ctx, pool, first.ID, claimed.LeaseToken, step); err != nil {
		t.Fatal(err)
	}
	if err := Finish(ctx, pool, first.ID, claimed.LeaseToken, End{State: "stopped", Reason: "CALL_BUDGET: six calls", Offers: []string{"continue"}}); err != nil {
		t.Fatal(err)
	}
	followUp, err := createRun(ctx, pool, "alice", &first.ID)
	if err != nil {
		t.Fatal(err)
	}

	conversation, turns, err := ConversationOf(ctx, pool, first.ID, atSignIn("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if conversation.ID != first.ID || conversation.Turns != 2 || conversation.Latest.ID != followUp.ID || len(conversation.Offers) != 0 {
		t.Fatalf("conversation = %+v; want two turns, the queued follow-up newest, with no offers yet", conversation)
	}
	if len(turns) != 2 || turns[0].ID != first.ID || turns[1].ID != followUp.ID {
		t.Fatalf("turns = %+v; want the first run, then its follow-up", turns)
	}
	if len(turns[0].Steps) != 1 || turns[0].Steps[0].Note != "Read FERRY-1" || turns[0].Steps[0].Kind != "model" {
		t.Fatalf("steps = %+v; want the model step's note", turns[0].Steps)
	}
	if len(turns[0].Frames) != 2 || turns[0].Frames[0].Name != "reply" || turns[0].Frames[1].Name != frameEnd {
		t.Fatalf("frames = %+v; want the reply, then the end", turns[0].Frames)
	}
	if len(turns[1].Steps) != 0 || len(turns[1].Frames) != 0 {
		t.Fatalf("the queued follow-up = %+v; want no steps or frames", turns[1])
	}

	if err := Stop(ctx, pool, followUp.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `update going_run_events set data = data || '{"offers":["continue"]}' where run_id = $1 and name = 'end'`, followUp.ID)
	if conversation, _, err = ConversationOf(ctx, pool, first.ID, atSignIn("alice")); err != nil || len(conversation.Offers) != 1 {
		t.Fatalf("conversation after its newest run offered to continue = %+v, %v", conversation, err)
	}
	for _, tc := range []struct{ name, id, login string }{
		{"another person", first.ID, "bob"},
		{"a later run's ID", followUp.ID, "alice"},
	} {
		if _, _, err := ConversationOf(ctx, pool, tc.id, atSignIn(tc.login)); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the conversation as %s: %v; want none", tc.name, err)
		}
	}
}

type turnBetween struct {
	*store.Pool
	between func()
}

func (q *turnBetween) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if between := q.between; between != nil {
		q.between = nil
		between()
	}
	return q.Pool.Query(ctx, sql, args...)
}

// TestATokenReadsNoTurnThatStartsInTheBrowserWhileItReadsTheConversation: a personal token reads the
// conversation whose newest turn it asked, and a turn that its person starts in the browser while
// the read runs, after the read has found the newest turn and before it reads the turns, does not
// reach the token, which may not read the conversation once that turn is its newest.
func TestATokenReadsNoTurnThatStartsInTheBrowserWhileItReadsTheConversation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	execTest(t, pool, `insert into projects (key, name, default_assignee, visibility) values ('HIDE', 'Hidden', 'alice', 'private')`)
	token := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{TokenID: "token-1"}, Credential: &model.Credential{TokenID: "token-1"}}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := Create(ctx, tx, NewRun{ID: uuid.NewString(), Asker: token, Words: "Pelicans in spring", Level: "standard", Mode: "ask"},
		Grant{Kind: "header", Login: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Stop(ctx, pool, asked.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	if _, turns, err := ConversationOf(ctx, pool, asked.ID, token); err != nil || len(turns) != 1 {
		t.Fatalf("the token reads the conversation of its own turn: %d turns, %v; want its one turn", len(turns), err)
	}
	var browser Run
	read := &turnBetween{Pool: pool, between: func() {
		if browser, err = createRun(ctx, pool, "alice", &asked.ID); err != nil {
			t.Error(err)
		}
	}}
	_, turns, err := ConversationOf(ctx, read, asked.ID, token)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if browser.ID == "" {
		t.Fatal("no turn started in the browser while the token read the conversation")
	}
	if slices.ContainsFunc(turns, func(turn Turn) bool { return turn.ID == browser.ID }) {
		t.Errorf("the token read the turn %s that started in the browser while it read the conversation: %d turns", browser.ID, len(turns))
	}
	if _, _, err := ConversationOf(ctx, pool, asked.ID, token); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("once the browser's turn is the newest, the token reads the conversation: %v; want no rows", err)
	}
}
