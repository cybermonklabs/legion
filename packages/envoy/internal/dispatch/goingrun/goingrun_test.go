package goingrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	_ "github.com/sjawhar/envoy/internal/dispatch/refs" // Register the graph's author-private reads as the server does.
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func atSignIn(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}}
}

func createTestRun(t *testing.T, pool *store.Pool, login string) Run {
	t.Helper()
	run, err := createRun(t.Context(), pool, login, nil)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func createRun(ctx context.Context, pool *store.Pool, login string, continues *string) (Run, error) {
	return createRunIn(ctx, pool, login, "", continues)
}

func createRunIn(ctx context.Context, pool *store.Pool, login, project string, continues *string) (Run, error) {
	var hints *Context
	if project != "" {
		hints = &Context{Project: project}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback(ctx)
	run, err := Create(ctx, tx, NewRun{
		ID: uuid.NewString(), Asker: atSignIn(login), Words: "Pelicans in spring", Context: hints, Level: "standard", Mode: "ask", Continues: continues,
	}, Grant{Kind: "header", Login: login})
	if err != nil {
		return Run{}, err
	}
	return run, tx.Commit(ctx)
}

func claimTestRun(t *testing.T, pool *store.Pool, instance, wantID string) *Claimed {
	t.Helper()
	claimed, err := Claim(t.Context(), pool, instance, 1)
	if err != nil || claimed == nil || claimed.ID != wantID {
		t.Fatalf("claim for %s: %+v, %v; want %s", instance, claimed, err, wantID)
	}
	return claimed
}

func execTest(t *testing.T, pool *store.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestFollowUpRequiresTheOwnersLatestEndedRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	if _, err := createRun(ctx, pool, "bob", &first.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("follow another person's run: %v", err)
	}
	if _, err := createRun(ctx, pool, "alice", &first.ID); !errors.Is(err, ErrNotEnded) {
		t.Fatalf("follow a queued run: %v", err)
	}
	if err := Stop(ctx, pool, first.ID, atSignIn("alice"), "stopped by its person"); err != nil {
		t.Fatal(err)
	}
	followUp, err := createRun(ctx, pool, "alice", &first.ID)
	if err != nil || followUp.Conversation != first.ID || followUp.Continues == nil || *followUp.Continues != first.ID {
		t.Fatalf("follow the ended run: %+v %v", followUp, err)
	}
	if _, err := createRun(ctx, pool, "alice", &first.ID); !errors.Is(err, ErrNotLatest) {
		t.Fatalf("create a second child of an ended run: %v", err)
	}
}

func TestAnExpiredRunLeaseCanBeTakenOver(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	first := claimTestRun(t, pool, "first", run.ID)
	if next, err := Claim(t.Context(), pool, "second", 1); err != nil || next != nil {
		t.Fatalf("claim with live lease: %+v, %v; want no claim", next, err)
	}
	step := NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{}`), Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"before takeover"}`)}}}
	if sequence, err := Step(t.Context(), pool, run.ID, first.LeaseToken, step); err != nil || sequence != 1 {
		t.Fatalf("save before takeover: sequence=%d, %v", sequence, err)
	}
	execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '1 second', budget_used = budget_used || '{"queued_ms":17}'::jsonb where id = $1`, run.ID)
	if err := Recover(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	// A new claim, even by the same instance, must issue a fresh token and preserve queue time.
	second := claimTestRun(t, pool, "first", run.ID)
	if second.LeaseToken == first.LeaseToken || !second.LeaseEndsAt.After(first.LeaseEndsAt) || second.Used.QueuedMS != 17 {
		t.Fatalf("takeover did not replace lease and preserve queue time: %+v", second)
	}
	if len(second.History) != 1 || second.History[0].Number != 1 || string(second.History[0].Body) != "{}" {
		t.Fatalf("takeover history = %+v, want the saved model step", second.History)
	}
	if sequence, err := Step(t.Context(), pool, run.ID, second.LeaseToken, step); err != nil || sequence != 1 {
		t.Fatalf("retry after takeover: sequence=%d, %v; want original step's sequence", sequence, err)
	}
	if err := Finish(t.Context(), pool, run.ID, second.LeaseToken, End{State: "done"}); err != nil {
		t.Fatalf("end the run after its takeover: %v", err)
	}
	followUp, err := createRun(t.Context(), pool, "alice", &run.ID)
	if err != nil || followUp.Conversation != run.ID {
		t.Fatalf("continue the run after its takeover: %+v, %v; want conversation %s", followUp, err, run.ID)
	}
	claimTestRun(t, pool, "second", followUp.ID)
}

func TestARunWhoseWorkStopsThreeTimesEnds(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	for range 3 {
		claimTestRun(t, pool, "worker", run.ID)
		execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run.ID)
	}
	if next, err := Claim(t.Context(), pool, "worker", 1); err != nil || next != nil {
		t.Fatalf("the claim after three stops = %+v, %v; want none", next, err)
	}
	var state, reason string
	if err := pool.QueryRow(t.Context(), `select state, stop_reason from going_runs where id = $1`, run.ID).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || !strings.HasPrefix(reason, "AGENT_KILLED: ") {
		t.Fatalf("the run is %s, %q; want failed, with the reason that its work stopped", state, reason)
	}
}

// TestAnAgentThatExitsLeavesARunWhoseLeaseEndedToTheClaim: an agent holds two runs whose leases
// ended, as a step that gave up its lease leaves them, and one whose lease is live. When it exits,
// the live run goes back to the queue with nothing counted against it, and the other two stay for
// the next claim, which counts each as a stop of its work. After the server's stop for a deploy one
// agent takes all three again, so the claim after the third stop ends both AGENT_KILLED and takes
// the live run. After a crash each run is taken alone, by an agent that holds no other run.
func TestAnAgentThatExitsLeavesARunWhoseLeaseEndedToTheClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		crashed bool
		exits   int
	}{{"the agent exited", true, 1}, {"the server stopped it for a deploy", false, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), storetest.Open(t).Pool
			ended := []string{createTestRun(t, pool, "alice").ID, createTestRun(t, pool, "bob").ID}
			live := createTestRun(t, pool, "carol").ID
			for exit := range tc.exits {
				instance := fmt.Sprintf("agent-%d", exit)
				for _, id := range append(slices.Clone(ended), live) {
					if claimed, err := Claim(ctx, pool, instance, 0); err != nil || claimed == nil || claimed.ID != id {
						t.Fatalf("claim %d of %s: %+v, %v; want %s", exit+1, instance, claimed, err, id)
					}
				}
				execTest(t, pool, `update going_runs set lease_ends_at = statement_timestamp() - interval '1 second' where id = any($1::uuid[])`, ended)
				if freed, alone, err := ReleaseInstance(ctx, pool, instance, tc.crashed); err != nil || freed != 3 || alone {
					t.Fatalf("release %s: %d freed, alone %t, %v; want its 3 runs freed", instance, freed, alone, err)
				}
			}
			if tc.crashed {
				for i, id := range append(slices.Clone(ended), live) {
					instance := fmt.Sprintf("alone-%d", i)
					if claimed, err := Claim(ctx, pool, instance, 0); err != nil || claimed == nil || claimed.ID != id {
						t.Fatalf("the claim of %s after the crash: %+v, %v; want %s", instance, claimed, err, id)
					}
					if claimed, err := Claim(ctx, pool, instance, 0); err != nil || claimed != nil {
						t.Fatalf("%s took %+v, %v beside run %s; want nothing until that run saves a step", instance, claimed, err, id)
					}
				}
				for id, want := range map[string]int{ended[0]: 1, ended[1]: 1, live: 0} {
					var kills int
					if err := pool.QueryRow(ctx, `select kills from going_runs where id = $1`, id).Scan(&kills); err != nil {
						t.Fatal(err)
					}
					if kills != want {
						t.Errorf("after the crash and the claim of each run alone, run %s counts %d stops of its work; want %d", id, kills, want)
					}
				}
				return
			}
			for range ended {
				if claimed, err := Claim(ctx, pool, "agent-last", 0); err != nil || claimed != nil {
					t.Fatalf("the claim after three exits took %+v, %v; want each run whose lease ended three times ended", claimed, err)
				}
			}
			if claimed, err := Claim(ctx, pool, "agent-last", 0); err != nil || claimed == nil || claimed.ID != live {
				t.Fatalf("the claim after the ended runs took %+v, %v; want the run whose lease was live at each exit", claimed, err)
			}
			for _, id := range ended {
				var state, reason string
				if err := pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1`, id).Scan(&state, &reason); err != nil {
					t.Fatal(err)
				}
				if state != "failed" || reason != killedUnended {
					t.Errorf("run %s is %s, %q; want failed, %q", id, state, reason, killedUnended)
				}
			}
			var kills int
			if err := pool.QueryRow(ctx, `select kills from going_runs where id = $1`, live).Scan(&kills); err != nil {
				t.Fatal(err)
			}
			if kills != 0 {
				t.Errorf("the run whose lease was live at each of three exits counts %d stops of its work, want none", kills)
			}
		})
	}
}

// TestRecoverPutsARunWhoseLeaseRanOutBackInTheQueue puts back in the queue, with one stop counted,
// a run whose lease ran out an hour ago, and leaves a run asked a day ago whose lease is live: a
// run has no time limit, so neither its age nor the time its agent was away ends it.
func TestRecoverPutsARunWhoseLeaseRanOutBackInTheQueue(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	lost, old := createTestRun(t, pool, "alice"), createTestRun(t, pool, "carol")
	claimTestRun(t, pool, "first", lost.ID)
	claimTestRun(t, pool, "third", old.ID)
	execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '1 hour' where id = $1`, lost.ID)
	facts.Exec(t, pool, `update going_runs set created_at = created_at - interval '1 day' where id = $1`, old.ID)
	if err := Recover(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id, state string
		kills     int
		held      bool
	}{
		{lost.ID, "queued", 1, false},
		{old.ID, "working", 0, true},
	} {
		var state, reason string
		var kills int
		var held bool
		if err := pool.QueryRow(t.Context(), `select state, coalesce(stop_reason, ''), kills, lease_token is not null from going_runs where id = $1`,
			want.id).Scan(&state, &reason, &kills, &held); err != nil {
			t.Fatal(err)
		}
		if state != want.state || reason != "" || kills != want.kills || held != want.held {
			t.Errorf("after Recover the run is %s %q with %d stops, held %t; want %s with no reason, %d stops, held %t",
				state, reason, kills, held, want.state, want.kills, want.held)
		}
	}
}

// TestRenewKeepsTheLeaseOfARunAskedOverAnHourAgo renews the live lease of a run asked two hours
// ago: a run has no time limit, so its age refuses no renewal.
func TestRenewKeepsTheLeaseOfARunAskedOverAnHourAgo(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	claimed := claimTestRun(t, pool, "first", run.ID)
	facts.Exec(t, pool, `update going_runs set created_at = created_at - interval '2 hours' where id = $1`, run.ID)
	until, err := Renew(t.Context(), pool, run.ID, "first", claimed.LeaseToken)
	if err != nil || until.Before(claimed.LeaseEndsAt) {
		t.Fatalf("the renewal of a run asked two hours ago = %s, %v; want its lease kept, to end at or after %s", until, err, claimed.LeaseEndsAt)
	}
	var state, token string
	if err := pool.QueryRow(t.Context(), `select state, lease_token::text from going_runs where id = $1`, run.ID).Scan(&state, &token); err != nil {
		t.Fatal(err)
	}
	if state != "working" || token != claimed.LeaseToken {
		t.Errorf("after the renewal the run is %s with token %s; want working with its token %s", state, token, claimed.LeaseToken)
	}
}

func TestClaimSkipsAPersonWhoseRunLockIsHeld(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	second := createTestRun(t, pool, "bob")
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '1 minute' where id = $1`, first.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context())
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('going_runs:alice', 0))`); err != nil {
		t.Fatal(err)
	}
	claimed, err := Claim(ctx, pool, "worker", 1)
	if err != nil || claimed == nil || claimed.ID != second.ID {
		t.Fatalf("claim while Alice is locked: %+v %v, want Bob's run %s", claimed, err, second.ID)
	}
}

func TestOnlyTheLiveLeaseCanWriteARun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	old := claimTestRun(t, pool, "first", run.ID)
	step := NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{"text":"pelicans"}`), Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"pelicans"}`)}}}
	assertFenced := func() {
		t.Helper()
		if _, err := Renew(ctx, pool, run.ID, "first", old.LeaseToken); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("renew stale lease: %v", err)
		}
		if _, err := Step(ctx, pool, run.ID, old.LeaseToken, step); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("save step with stale lease: %v", err)
		}
		if _, err := Append(ctx, pool, run.ID, old.LeaseToken, step.Frames); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("append with stale lease: %v", err)
		}
		if err := Finish(ctx, pool, run.ID, old.LeaseToken, End{State: "done"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("finish with stale lease: %v", err)
		}
	}
	execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run.ID)
	assertFenced() // Expiry itself fences, even with no replacement yet.
	live := claimTestRun(t, pool, "second", run.ID)
	assertFenced()
	if _, err := Renew(ctx, pool, run.ID, "first", live.LeaseToken); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("renew another instance's lease: %v", err)
	}
	if until, err := Renew(ctx, pool, run.ID, "second", live.LeaseToken); err != nil || until.Before(live.LeaseEndsAt) {
		t.Fatalf("renew live lease: %v, %v", until, err)
	}
	if seq, err := Step(ctx, pool, run.ID, live.LeaseToken, step); err != nil || seq != 1 {
		t.Fatalf("save step with live lease: sequence=%d, %v", seq, err)
	}
	if seq, err := Step(ctx, pool, run.ID, live.LeaseToken, step); err != nil || seq != 1 {
		t.Fatalf("retry same saved step: sequence=%d, %v", seq, err)
	}
	if err := Finish(ctx, pool, run.ID, live.LeaseToken, End{State: "done"}); err != nil {
		t.Fatal(err)
	}
	state, frames, _, err := Frames(ctx, pool, run.ID, atSignIn("alice"), 1)
	if err != nil || state != "done" || len(frames) != 1 || frames[0].Name != "end" || frames[0].Sequence != 2 {
		t.Fatalf("state and frames after step: %q %+v %v", state, frames, err)
	}
}

func TestRunRetainsFirstStepAndFirstTextTimes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	run := createTestRun(t, pool, "alice")
	claimed := claimTestRun(t, pool, "worker", run.ID)
	read := func() Run {
		t.Helper()
		result, err := Read(ctx, pool, run.ID, atSignIn("alice"))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	appendFrame := func(name, data string) {
		t.Helper()
		if _, err := Append(ctx, pool, run.ID, claimed.LeaseToken, []Frame{{Name: name, Data: []byte(data)}}); err != nil {
			t.Fatal(err)
		}
	}
	step := func(n int, frames ...Frame) {
		t.Helper()
		if _, err := Step(ctx, pool, run.ID, claimed.LeaseToken, NewStep{Number: n, Kind: "model", Body: json.RawMessage(`{}`), Frames: frames}); err != nil {
			t.Fatal(err)
		}
	}
	appendFrame("call", `{}`)
	if first := read(); first.FirstStepAt != nil || first.FirstTextAt != nil {
		t.Fatalf("call frame set first times: %+v", first)
	}
	step(1, Frame{Name: "reply", Data: []byte(`{"text":""}`)})
	first := read()
	if first.FirstStepAt == nil || first.FirstStepAt.Before(run.CreatedAt) || first.FirstTextAt != nil {
		t.Fatalf("first step with no text returned step=%v, text=%v", first.FirstStepAt, first.FirstTextAt)
	}
	appendFrame("reply", `{"text":"first words"}`)
	withText := read()
	if withText.FirstTextAt == nil || withText.FirstTextAt.Before(*first.FirstStepAt) {
		t.Fatalf("first text time: %v, want at or after %v", withText.FirstTextAt, first.FirstStepAt)
	}
	step(2, Frame{Name: "reply", Data: []byte(`{"text":"later words"}`)})
	finished := read()
	if finished.FirstStepAt == nil || !finished.FirstStepAt.Equal(*first.FirstStepAt) || finished.FirstTextAt == nil || !finished.FirstTextAt.Equal(*withText.FirstTextAt) {
		t.Fatalf("a later step changed the first times to %v and %v", finished.FirstStepAt, finished.FirstTextAt)
	}
}

func TestARunWritesOneRunRecord(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	var records bytes.Buffer
	ctx := WithRecordLogger(t.Context(), slog.New(slog.NewJSONHandler(&records, nil)), "3482759d")
	for _, finishBy := range []string{"finish", "stop", "third stop"} {
		t.Run(finishBy, func(t *testing.T) {
			records.Reset()
			run := createTestRun(t, pool, "alice")
			claimed := claimTestRun(t, pool, "worker", run.ID)
			if _, err := Step(ctx, pool, run.ID, claimed.LeaseToken, NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{}`), Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"private answer"}`)}}}); err != nil {
				t.Fatal(err)
			}
			// Give the record an unambiguous timing control; these are the stored times it must read.
			facts.Exec(t, pool, `update going_runs set created_at = now() - interval '5 seconds', first_text_at = now() - interval '3 seconds' where id = $1`, run.ID)
			if records.Len() != 0 {
				t.Fatalf("active run logged a terminal record: %s", &records)
			}
			wantOutcome, wantTokens := "stopped", float64(0)
			switch finishBy {
			case "finish":
				wantOutcome, wantTokens = "done", 40
				refused := errors.New("refuse the terminal commit")
				failCommit := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return refused })
				if err := Finish(failCommit, pool, run.ID, claimed.LeaseToken, End{State: "done"}); !errors.Is(err, refused) {
					t.Fatalf("injected terminal commit failure: %v", err)
				}
				state, frames, _, err := Frames(ctx, pool, run.ID, atSignIn("alice"), 1)
				if err != nil || state != "working" || len(frames) != 0 || records.Len() != 0 {
					t.Fatalf("failed commit escaped: state=%q frames=%+v err=%v records=%s", state, frames, err, &records)
				}
				if err := Finish(ctx, pool, run.ID, claimed.LeaseToken, End{State: "done", Used: Used{Calls: 1, Tokens: 40}}); err != nil {
					t.Fatal(err)
				}
				if err := Finish(ctx, pool, run.ID, claimed.LeaseToken, End{State: "done"}); !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("repeated finish: %v", err)
				}
			case "stop":
				if err := Stop(ctx, pool, run.ID, atSignIn("alice"), "stopped by its person"); err != nil {
					t.Fatal(err)
				}
			case "third stop":
				wantOutcome = "failed"
				execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '6 minutes', kills = 2 where id = $1`, run.ID)
				if err := Recover(ctx, pool); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if extra, err := Claim(ctx, pool, "another worker", 1); err != nil || extra != nil {
						t.Fatalf("claim the run at its third stop: %+v, %v; want it ended", extra, err)
					}
				}
			}
			if err := Stop(ctx, pool, run.ID, atSignIn("alice"), "repeat stop"); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(records.String()), "\n")
			var fields map[string]any
			if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &fields) != nil {
				t.Fatalf("want one structured record, got %s", &records)
			}
			for key, want := range map[string]any{"aid": "bar-run", "run": run.ID, "build": "3482759d", "outcome": wantOutcome, "first_text_ms": float64(2000), "output_tokens": wantTokens} {
				if got := fields[key]; got != want {
					t.Errorf("%s = %v, want %v", key, got, want)
				}
			}
			if strings.Contains(records.String(), "Pelicans in spring") || strings.Contains(records.String(), "private answer") {
				t.Errorf("terminal record contains private run text: %s", &records)
			}
			ended, err := Read(ctx, pool, run.ID, atSignIn("alice"))
			if err != nil || ended.State != wantOutcome || ended.FinishedAt == nil {
				t.Fatalf("read the committed terminal run: %+v %v", ended, err)
			}
			whole, _ := fields["whole_ms"].(float64)
			if whole != float64(ended.FinishedAt.Sub(ended.CreatedAt).Milliseconds()) {
				t.Errorf("whole_ms = %v, want the stored start to end duration", whole)
			}
		})
	}
}

func TestAFollowUpPlansWhatAPartlyMadeChangeLeft(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, tc := range []struct {
		name, kind, second, plan, reversal string
		changed, dropped                   bool
	}{
		{"all made", "field", "done", "done", "", true, false},
		{"one failed", "field", "failed", "done", "", false, false},
		{"one never written", "field", "approved", "approved", "", false, false},
		{"one whose outcome is not known", "field", "unknown", "approved", "", false, false},
		{"one failed after a new issue was made", "create", "failed", "done", "", true, false},
		{"the rest left out by its person", "field", "skipped", "done", "", true, false},
		{"turned down by its person", "", "skipped", "rejected", "", false, true},
		{"made and undone", "field", "skipped", "done", `{}`, false, true},
		{"made and undone field by field", "field", "skipped", "done",
			`{"plan": 1, "row": 0, "fields": [{"field": "title", "ok": true, "message": "reversed"}]}`, false, true},
		{"made and its undo refused", "field", "skipped", "done",
			`{"plan": 1, "row": 0, "fields": [{"field": "title", "ok": false, "message": "kept; Dispatch refused to reverse it"}]}`, true, false},
		{"made and undone in part", "field", "skipped", "done",
			`{"plan": 1, "row": 0, "fields": [{"field": "title", "ok": true, "message": "reversed"}, {"field": "priority", "ok": false, "message": "kept; the field is no longer the run's change"}]}`, true, false},
		{"a new issue undone beside the issue it leaves closed", "create", "skipped", "done",
			`{"plan": 1, "row": 0, "fields": [{"field": "status", "ok": true, "message": "reversed"}, {"field": "issue", "ok": false, "beside": true, "message": "the issue it made stays, closed; Undo does not delete an issue"}]}`, false, true},
		{"a new issue kept beside the issue it leaves", "create", "skipped", "done",
			`{"plan": 1, "row": 0, "fields": [{"field": "status", "ok": false, "message": "kept; Dispatch refused to reverse it"}, {"field": "issue", "ok": false, "beside": true, "message": "the issue it made stays, closed; Undo does not delete an issue"}]}`, true, false},
	} {
		login := strings.ReplaceAll(tc.name, " ", "-")
		run := createTestRun(t, pool, login)
		execTest(t, pool, `insert into going_plans (run_id, plan, state, step, summary, version, proposal) values ($1, 1, $2, 1, 's', 'v', '{}')`, run.ID, tc.plan)
		execTest(t, pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			values ($1, 1, 0, '{}', '{}', 'done', '{}'), ($1, 1, 1, '{}', '{}', $2, '{}')`, run.ID, tc.second)
		if tc.kind != "" {
			execTest(t, pool, `insert into going_plan_landings (run_id, plan, row, step, call, answer, effect)
			values ($1, 1, 0, 1, 1, '{}', jsonb_build_object('kind', $2::text))`, run.ID, tc.kind)
		}
		if tc.reversal != "" {
			execTest(t, pool, `update going_plan_landings set reversal = $2::jsonb where run_id = $1`, run.ID, tc.reversal)
		}
		if err := Stop(t.Context(), pool, run.ID, atSignIn(login), "ended"); err != nil {
			t.Fatal(err)
		}
		next, err := createRun(t.Context(), pool, login, &run.ID)
		if err != nil {
			t.Fatal(err)
		}
		turns, err := EarlierTurns(t.Context(), pool, next.ID, atSignIn(login), 8)
		if err != nil || len(turns) != 1 || turns[0].Changed != tc.changed || turns[0].Dropped != tc.dropped {
			t.Errorf("%s: earlier turns = %+v, %v; want changed %t and dropped %t", tc.name, turns, err, tc.changed, tc.dropped)
		}
	}
}

func TestAParkedPlanCountsWhatItsTurnSpent(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	run := createTestRun(t, pool, "parked")
	claimed := claimTestRun(t, pool, "planner", run.ID)
	execTest(t, pool, `insert into going_plans (run_id, plan, state, step, summary, version, proposal) values ($1, 1, 'waiting', 1, 's', 'v', '{}')`, run.ID)
	if err := ParkPlan(ctx, pool, run.ID, claimed.LeaseToken, Used{Calls: 2, WorkingMS: 1500, Tokens: 340, ModelMS: 900}); err != nil {
		t.Fatal(err)
	}
	var calls, tokens int
	var working, modelMS int64
	if err := pool.QueryRow(ctx, `select coalesce((budget_used->>'calls')::int, 0), coalesce((budget_used->>'working_ms')::bigint, 0),
		coalesce((budget_used->>'tokens')::int, 0), coalesce((budget_used->>'model_ms')::bigint, 0) from going_runs where id = $1`, run.ID).
		Scan(&calls, &working, &tokens, &modelMS); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || working != 1500 || tokens != 340 || modelMS != 900 {
		t.Fatalf("after its plan was parked the run counts %d calls, %d ms working, %d tokens and %d model ms; want the turn's 2, 1500, 340 and 900",
			calls, working, tokens, modelMS)
	}
}

func TestARunThatEndsUnfinishedNamesEachApprovedChangeItDidNotMake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rows []int
		want string
	}{
		{nil, "the work on this run stopped three times"},
		{[]int{1}, "approved change 2 was not made"},
		{[]int{0, 2, 3}, "approved changes 1, 3 and 4 were not made"},
	} {
		if got := unmadeChanges(tc.rows); got != tc.want {
			t.Errorf("unmadeChanges(%v) = %q, want %q", tc.rows, got, tc.want)
		}
	}
}

func TestARunThatEndsForItsWorkerNamesTheApprovedChangesItDidNotMake(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	const unmade = "approved changes 2 and 3 were not made; approved change 4 is possibly done"
	for _, tc := range []struct {
		name, login string
		end         func(t *testing.T, id string)
		want        func(reason string) bool
	}{
		{"its lease ran out a third time", "alice", func(t *testing.T, id string) {
			execTest(t, pool, `update going_runs set state = 'working', lease_owner = 'gone', lease_token = gen_random_uuid(),
				lease_ends_at = statement_timestamp() - interval '1 second', kills = 2 where id = $1`, id)
			if claimed, err := Claim(ctx, pool, "planner", 1); err != nil || claimed != nil {
				t.Fatalf("claim the run whose lease ran out a third time: %+v, %v; want it ended", claimed, err)
			}
		}, func(reason string) bool { return reason == killedUnended+"; "+unmade }},
		{"its worker died a third time", "bob", func(t *testing.T, id string) {
			claimTestRun(t, pool, "planner", id)
			execTest(t, pool, `update going_runs set kills = 2 where id = $1`, id)
			if _, _, err := ReleaseInstance(ctx, pool, "planner", true); err != nil {
				t.Fatal(err)
			}
		}, func(reason string) bool { return reason == killedAlone+"; "+unmade }},
	} {
		run := createTestRun(t, pool, tc.login)
		execTest(t, pool, `insert into going_plans (run_id, plan, state, step, summary, version, proposal) values ($1, 1, 'approved', 1, 's', 'v', '{}')`, run.ID)
		execTest(t, pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			values ($1, 1, 0, '{}', '{}', 'done', '{}'), ($1, 1, 1, '{}', '{}', 'approved', '{}'), ($1, 1, 2, '{}', '{}', 'approved', '{}'),
			($1, 1, 3, '{}', '{}', 'unknown', '{}')`, run.ID)
		tc.end(t, run.ID)
		var reason string
		if err := pool.QueryRow(ctx, `select coalesce(stop_reason, '') from going_runs where id = $1`, run.ID).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if !tc.want(reason) || !DispatchReason(reason) {
			t.Errorf("%s: the run ends with %q (known %t), want a reason Dispatch knows that names %q", tc.name, reason, DispatchReason(reason), unmade)
		}
	}
}

func TestAClaimTakesARunThatWasSetAsideAfterEveryOtherReadyRun(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	aside := createTestRun(t, pool, "alice")
	held := claimTestRun(t, pool, "planner", aside.ID)
	if err := HoldClaim(ctx, pool, aside.ID, held.LeaseToken, time.Minute); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `update going_runs set lease_ends_at = statement_timestamp() - interval '1 second' where id = $1`, aside.ID)
	ready := createTestRun(t, pool, "bob")
	claimTestRun(t, pool, "planner", ready.ID)
	claimTestRun(t, pool, "another-planner", aside.ID)
}

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestAnEarlierTurnHoldsEveryReplyOfItsRun(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	login := "every-reply"
	run := createTestRun(t, pool, login)
	execTest(t, pool, `insert into going_run_events (run_id, sequence, name, data) values
		($1, 1, 'reply', jsonb_build_object('text', 'The first answer.')),
		($1, 2, 'reply', jsonb_build_object('text', 'The question back.'))`, run.ID)
	if err := Stop(t.Context(), pool, run.ID, atSignIn(login), "ended"); err != nil {
		t.Fatal(err)
	}
	next, err := createRun(t.Context(), pool, login, &run.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := EarlierTurns(t.Context(), pool, next.ID, atSignIn(login), 8)
	if err != nil || len(turns) != 1 {
		t.Fatalf("earlier turns = %+v, %v; want one", turns, err)
	}
	if !strings.Contains(turns[0].Reply, "The first answer.") || !strings.Contains(turns[0].Reply, "The question back.") {
		t.Errorf("the earlier turn holds %q, want both replies of its run", turns[0].Reply)
	}
}

func TestDispatchReasonKnowsEachReasonThisPackageWritesAndNoOther(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		planRejected, historyTooLarge, killedUnended, killedAlone,
		"CALL_FAILED: " + unmadeChanges(nil), "CALL_FAILED: " + unmadeChanges([]int{0}),
		"CALL_FAILED: " + unmadeChanges([]int{0, 1}), "CALL_FAILED: " + unmadeChanges([]int{0, 4, 11}),
		fmt.Sprintf(timeBudgetWords, 90*time.Second, "fast") + timeBudgetNext, fmt.Sprintf(timeBudgetWords, 5*time.Minute, "standard") + timeBudgetNext,
		fmt.Sprintf(timeBudgetWords, 20*time.Minute, "deep") + timeBudgetNext, fmt.Sprintf(agentLostWords, 3*time.Minute) + agentLostNext,
		killedUnended + "; " + unmadeChanges([]int{1}), killedAlone + "; " + unmadeChanges([]int{0, 2}),
		fmt.Sprintf(timeBudgetWords, 5*time.Minute, "standard") + "; " + unmadeChanges([]int{0, 1, 2}) + timeBudgetNext,
		fmt.Sprintf(agentLostWords, 3*time.Minute) + "; " + unmadeChanges([]int{0, 1}) + agentLostNext,
		killedUnended + "; " + unmadeChanges([]int{1}) + "; " + possiblyDone([]int{3}), killedAlone + "; " + possiblyDone([]int{0, 2}),
	} {
		if !DispatchReason(reason) {
			t.Errorf("DispatchReason(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{
		"", "CALL_FAILED: could not read vault", "PLAN_REJECTED: by VAULT-1", "upstream transport failure",
		"CALL_FAILED: approved changes 1 and VAULT-1 were not made",
		fmt.Sprintf(timeBudgetWords, 5*time.Minute, "the vault") + timeBudgetNext,
		fmt.Sprintf(timeBudgetWords, 5*time.Minute, "standard"),
		killedUnended + "; " + unmadeChanges(nil), killedAlone + "; approved changes 1 and VAULT-1 were not made",
		killedAlone + "; " + possiblyDone([]int{3}) + "; " + unmadeChanges([]int{1}),
		fmt.Sprintf(timeBudgetWords, 5*time.Minute, "standard") + "; " + possiblyDone([]int{0}) + timeBudgetNext,
		fmt.Sprintf(agentLostWords, 3*time.Minute) + "; " + possiblyDone([]int{0, 1, 4}) + agentLostNext,
		"AGENT_LOST: by VAULT-1", fmt.Sprintf(agentLostWords, 3*time.Minute),
	} {
		if DispatchReason(reason) {
			t.Errorf("DispatchReason(%q) = true, want false", reason)
		}
	}
}

// TestAClaimRaisesTheShapeOfARunThePreviousReleaseQueued claims runs saved at shape 1, which notes no
// sources, and at shape 2, which notes them. An Ask run and an Auto-review run with nothing stored go
// to their mode's shape, so a build that claims only its older shape takes neither once it waits again.
// A run with a step saved at shape 2 goes to its mode's shape too. A run with a step saved at shape 1
// keeps it, since nothing notes where that step came from.
func TestAClaimRaisesTheShapeOfARunThePreviousReleaseQueued(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	for _, tc := range []struct {
		name, mode string
		shape      int
		saved      bool
		want       int
	}{
		{"an Ask run with nothing stored at shape 1", ModeAsk, 1, false, AskShape},
		{"an Auto-review run with nothing stored at shape 1", ModeAutoReview, 1, false, AutoReviewShape},
		{"an Ask run with a step saved at shape 1", ModeAsk, 1, true, 1},
		{"an Ask run with nothing stored at shape 2", ModeAsk, 2, false, AskShape},
		{"an Auto-review run with a step saved at shape 2", ModeAutoReview, 2, true, AutoReviewShape},
	} {
		run := createTestRun(t, pool, "alice")
		execTest(t, pool, `update going_runs set shape = $2, mode = $3 where id = $1`, run.ID, tc.shape, tc.mode)
		if tc.saved {
			execTest(t, pool, `insert into going_run_steps (run_id, step, kind, body, note) values ($1, 1, 'model', '{}', 'Read')`, run.ID)
		}
		claimed := claimTestRun(t, pool, "head", run.ID)
		if err := ReleaseClaim(ctx, pool, run.ID, claimed.LeaseToken); err != nil {
			t.Fatal(err)
		}
		var shape int
		if err := pool.QueryRow(ctx, `select shape from going_runs where id = $1`, run.ID).Scan(&shape); err != nil {
			t.Fatal(err)
		}
		if claimed.Shape != tc.want || shape != tc.want {
			t.Errorf("%s: the claim answered shape %d and the queued run holds %d; want %d", tc.name, claimed.Shape, shape, tc.want)
		}
		if err := Stop(ctx, pool, run.ID, atSignIn("alice"), "the next case"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheRunsOfAnAgentThatDiedAreClaimedEachAloneUntilItSavesAStep: an agent dies holding two runs,
// and neither is counted. Each is then taken only by an agent that holds no other run, and that agent
// takes no other run, nor one queued after them, until the run saves a new step. A death while the
// run is alone counts against it.
func TestTheRunsOfAnAgentThatDiedAreClaimedEachAloneUntilItSavesAStep(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	first, second := createTestRun(t, pool, "alice").ID, createTestRun(t, pool, "bob").ID
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '2 minutes' where id = $1`, first)
	facts.Exec(t, pool, `update going_runs set created_at = now() - interval '1 minute' where id = $1`, second)
	claim := func(instance, want string) *Claimed {
		t.Helper()
		claimed, err := Claim(ctx, pool, instance, 8)
		switch {
		case err != nil:
			t.Fatalf("claim for %s: %v", instance, err)
		case want == "" && claimed != nil:
			t.Fatalf("claim for %s took run %s; want nothing", instance, claimed.ID)
		case want != "" && (claimed == nil || claimed.ID != want):
			t.Fatalf("claim for %s took %+v; want run %s", instance, claimed, want)
		}
		return claimed
	}
	kills := func(id string) int {
		t.Helper()
		var kills int
		if err := pool.QueryRow(ctx, `select kills from going_runs where id = $1`, id).Scan(&kills); err != nil {
			t.Fatal(err)
		}
		return kills
	}
	saveStep := func(id string, held *Claimed) {
		t.Helper()
		if _, err := Step(ctx, pool, id, held.LeaseToken, NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}

	claim("agent-1", first)
	claim("agent-1", second)
	if freed, alone, err := ReleaseInstance(ctx, pool, "agent-1", true); err != nil || freed != 2 || alone {
		t.Fatalf("the death of agent-1: %d freed, alone %t, %v; want its 2 runs freed", freed, alone, err)
	}
	if a, b := kills(first), kills(second); a != 0 || b != 0 {
		t.Fatalf("the runs that agent-1 held side by side when it died count %d and %d deaths; want none", a, b)
	}
	later := createTestRun(t, pool, "carol").ID
	claim("agent-2", first)
	claim("agent-2", "")
	if _, alone, err := ReleaseInstance(ctx, pool, "agent-2", true); err != nil || !alone {
		t.Fatalf("the death of agent-2: alone %t, %v; want it alone with the first run", alone, err)
	}
	if a, b := kills(first), kills(second); a != 1 || b != 0 {
		t.Fatalf("after agent-2 died holding the first run alone, the runs count %d and %d deaths; want 1 and 0", a, b)
	}
	saveStep(first, claim("agent-3", first))
	claim("agent-3", "")
	held := claim("agent-4", second)
	claim("agent-4", "")
	saveStep(second, held)
	claim("agent-4", later)
}
