package goingrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	_ "github.com/sjawhar/envoy/internal/dispatch/refs" // Register the graph's author-private reads as the server does.
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func createTestRun(t *testing.T, pool *store.Pool, login string) Run {
	t.Helper()
	run, err := createRun(t.Context(), pool, login, nil)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func createRun(ctx context.Context, pool *store.Pool, login string, continues *string) (Run, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback(ctx)
	run, err := Create(ctx, tx, NewRun{
		ID: uuid.NewString(), Login: login, Words: "Pelicans in spring", Level: "standard", Mode: "ask", Continues: continues,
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
	if err := Stop(ctx, pool, first.ID, "alice", "stopped by its person"); err != nil {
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

func TestTheSweepDeletesALongConversationInSteps(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const oldest = "00000000-0000-4000-8000-000000000001"
	execTest(t, pool, `
		with ids as (
			select n, ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid as id from generate_series(1, $1::int) n
		)
		insert into going_runs (id, author_login, words, state, conversation_id, continues, created_at)
		select run.id, 'alice', 'Pelicans in spring', 'done', first.id, before.id, now() - interval '9 days' + run.n * interval '1 second'
		from ids run join ids first on first.n = 1 left join ids before on before.n = run.n - 1
	`, sweptRunsAtOnce+1)
	count := func(query string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const left, gone = `select count(*) from going_runs`, `select count(*) from graph_nodes where kind = 'interaction' and state = 'gone'`

	writer, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	if _, err := writer.Exec(t.Context(), `select from going_runs where id = $1 for update`, oldest); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(t.Context(), pool); err != nil {
		t.Fatalf("sweep while a writer holds the oldest run: %v", err)
	}
	if runs, nodes := count(left), count(gone); runs != 1 || nodes != sweptRunsAtOnce {
		t.Fatalf("a sweep stopped at the oldest run left %d runs and %d gone nodes, want 1 and %d", runs, nodes, sweptRunsAtOnce)
	}
	if err := writer.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(t.Context(), pool); err != nil {
		t.Fatalf("sweep the rest: %v", err)
	}
	if runs, nodes := count(left), count(gone); runs != 0 || nodes != sweptRunsAtOnce+1 {
		t.Fatalf("the next sweep left %d runs and %d gone nodes, want none and %d", runs, nodes, sweptRunsAtOnce+1)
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
}

func TestClaimSkipsAPersonWhoseRunLockIsHeld(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	first := createTestRun(t, pool, "alice")
	second := createTestRun(t, pool, "bob")
	execTest(t, pool, `update going_runs set created_at = now() - interval '1 minute' where id = $1`, first.ID)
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
	state, frames, err := Frames(ctx, pool, run.ID, "alice", 1)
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
		result, err := Read(ctx, pool, run.ID, "alice")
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
	appendFrame("tool", `{}`)
	if first := read(); first.FirstStepAt != nil || first.FirstTextAt != nil {
		t.Fatalf("tool frame set first times: %+v", first)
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
	for _, finishBy := range []string{"finish", "stop", "recover"} {
		t.Run(finishBy, func(t *testing.T) {
			records.Reset()
			run := createTestRun(t, pool, "alice")
			claimed := claimTestRun(t, pool, "worker", run.ID)
			if _, err := Step(ctx, pool, run.ID, claimed.LeaseToken, NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{}`), Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"private answer"}`)}}}); err != nil {
				t.Fatal(err)
			}
			// Give the record an unambiguous timing control; these are the stored times it must read.
			execTest(t, pool, `update going_runs set created_at = now() - interval '5 seconds', first_text_at = now() - interval '3 seconds' where id = $1`, run.ID)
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
				state, frames, err := Frames(ctx, pool, run.ID, "alice", 1)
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
				if err := Stop(ctx, pool, run.ID, "alice", "stopped by its person"); err != nil {
					t.Fatal(err)
				}
			case "recover":
				execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '6 minutes' where id = $1`, run.ID)
				if extra, err := Claim(ctx, pool, "another worker", 1); err != nil || extra != nil {
					t.Fatalf("claim after working budget: %+v, %v", extra, err)
				}
				if err := Recover(ctx, pool); err != nil {
					t.Fatal(err)
				}
				if err := Recover(ctx, pool); err != nil {
					t.Fatal(err)
				}
				_, frames, err := Frames(ctx, pool, run.ID, "alice", 1)
				var end struct{ Offers []string }
				if err != nil || len(frames) != 1 || json.Unmarshal(frames[0].Data, &end) != nil || !slices.Equal(end.Offers, []string{"continue"}) {
					t.Fatalf("recovery did not offer continue: %+v %v", frames, err)
				}
			}
			if err := Stop(ctx, pool, run.ID, "alice", "repeat stop"); err != nil {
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
			ended, err := Read(ctx, pool, run.ID, "alice")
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

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }
