package goingrun

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestConversationsListTheOwnersNewestFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	if err := Stop(ctx, pool, first.ID, "alice", "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	followUp, err := createRun(ctx, pool, "alice", &first.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := createTestRun(t, pool, "alice")
	createTestRun(t, pool, "bob")
	execTest(t, pool, `update going_runs set created_at = now() - interval '3 hours', finished_at = now() - interval '3 hours' where id = $1`, first.ID)
	execTest(t, pool, `update going_runs set created_at = now() - interval '2 hours' where id = $1`, other.ID)
	execTest(t, pool, `update going_runs set created_at = now() - interval '1 hour' where id = $1`, followUp.ID)

	listed, total, err := ConversationsOf(ctx, pool, "alice", 10, 0)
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
	page, total, err := ConversationsOf(ctx, pool, "alice", 1, 1)
	if err != nil || total != 2 || len(page) != 1 || page[0].ID != other.ID {
		t.Fatalf("the second page of one = %d %+v, %v; want %s of two", total, page, err, other.ID)
	}
	mine, total, err := ConversationsOf(ctx, pool, "bob", 10, 0)
	if err != nil || total != 1 || len(mine) != 1 || mine[0].ID == first.ID || mine[0].ID == other.ID {
		t.Fatalf("bob's conversations = %d %+v, %v; want only his own", total, mine, err)
	}
}

func TestAConversationIsKeptSevenDaysAfterItsLastSavedTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	if err := Stop(ctx, pool, run.ID, "alice", "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `update going_runs set created_at = now() - interval '8 days', finished_at = now() - interval '6 days' where id = $1`, run.ID)
	if _, err := Read(ctx, pool, run.ID, "alice"); err != nil {
		t.Fatalf("read a run whose result was saved six days ago: %v", err)
	}
	if listed, _, err := ConversationsOf(ctx, pool, "alice", 10, 0); err != nil || len(listed) != 1 {
		t.Fatalf("list a conversation whose result was saved six days ago: %+v, %v", listed, err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ConversationOf(ctx, pool, run.ID, "alice"); err != nil {
		t.Fatalf("the sweep removed a conversation whose result was saved six days ago: %v", err)
	}

	execTest(t, pool, `update going_runs set finished_at = now() - interval '7 days 1 minute' where id = $1`, run.ID)
	if _, err := Read(ctx, pool, run.ID, "alice"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read a run whose last turn was saved over seven days ago: %v; want none", err)
	}
	if listed, total, err := ConversationsOf(ctx, pool, "alice", 10, 0); err != nil || len(listed) != 0 || total != 0 {
		t.Fatalf("list an expired conversation: %d %+v, %v; want none", total, listed, err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from going_runs where id = $1`, run.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("runs left after the sweep: %d, %v; want none", left, err)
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

	conversation, turns, err := ConversationOf(ctx, pool, first.ID, "alice")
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

	if err := Stop(ctx, pool, followUp.ID, "alice", "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `update going_run_events set data = data || '{"offers":["continue"]}' where run_id = $1 and name = 'end'`, followUp.ID)
	if conversation, _, err = ConversationOf(ctx, pool, first.ID, "alice"); err != nil || len(conversation.Offers) != 1 {
		t.Fatalf("conversation after its newest run offered to continue = %+v, %v", conversation, err)
	}
	for _, tc := range []struct{ name, id, login string }{
		{"another person", first.ID, "bob"},
		{"a later run's ID", followUp.ID, "alice"},
	} {
		if _, _, err := ConversationOf(ctx, pool, tc.id, tc.login); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the conversation as %s: %v; want none", tc.name, err)
		}
	}
}
