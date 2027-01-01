package asks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARunThatANewerOneReplacedChangesNothing(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	started := NewRewriting{AskedBy: alice, Original: model.TextWording{}, Bound: time.Hour}
	replaced, newest := Rewriting{AskID: id, Run: "11111111-1111-4111-8111-111111111111"}, Rewriting{AskID: id, Run: "22222222-2222-4222-8222-222222222222"}
	start := func(run Rewriting) {
		t.Helper()
		tx := beginLocked(t, database)
		if _, err := run.Start(ctx, tx, started); err != nil {
			t.Fatalf("start run %s: %v", run.Run, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() (row string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select row_to_json(r)::text from ask_rewrites r where ask_id = $1`, id).Scan(&row); err != nil {
			t.Fatalf("read the run: %v", err)
		}
		return row
	}
	start(replaced)
	if _, err := database.Pool.Exec(ctx, `update ask_rewrites set state = 'failed', reason = 'stopped', finished_at = now() where ask_id = $1`, id); err != nil {
		t.Fatalf("end the first run: %v", err)
	}
	start(newest)

	text := "Who follows the crew?"
	for _, write := range []struct {
		name string
		by   func(Rewriting) error
	}{
		{"Beat", func(run Rewriting) error { return run.Beat(ctx, database.Pool) }},
		{"Draft", func(run Rewriting) error {
			_, err := run.Draft(ctx, database.Pool, &text, true)
			return err
		}},
		{"RecordCalls", func(run Rewriting) error { return run.RecordCalls(ctx, database.Pool, []byte(`[{"call": 1}]`)) }},
	} {
		before := stored()
		if err := write.by(replaced); err != nil {
			t.Fatalf("%s of the replaced run: %v", write.name, err)
		}
		if after := stored(); after != before {
			t.Errorf("%s of the replaced run changed the newest run from %s to %s", write.name, before, after)
		}
		if err := write.by(newest); err != nil {
			t.Fatalf("%s of the newest run: %v", write.name, err)
		}
		if after := stored(); after == before {
			t.Errorf("%s of the newest run changed nothing, so the case shows nothing", write.name)
		}
	}
}

// A run names its side question on its row only while it holds the row rewriting: the question of
// a run that a newer one replaced, or of one that wrote its outcome, fails with ErrRunEnded, which
// rolls the message's transaction back, and changes nothing.
func TestARunNamesItsQuestionOnlyWhileItHoldsItsRowRewriting(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	started := NewRewriting{AskedBy: alice, Original: model.TextWording{}, Bound: time.Hour}
	replaced, newest := Rewriting{AskID: id, Run: "11111111-1111-4111-8111-111111111111"}, Rewriting{AskID: id, Run: "22222222-2222-4222-8222-222222222222"}
	exec := func(what, sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, id); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	start := func(run Rewriting) {
		t.Helper()
		tx := beginLocked(t, database)
		if _, err := run.Start(ctx, tx, started); err != nil {
			t.Fatalf("start run %s: %v", run.Run, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(run Rewriting, message string) error {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the question's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			run.QueueQuestion(b, message)
			return nil
		}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	named := func() string {
		t.Helper()
		var message *string
		if err := database.Pool.QueryRow(ctx, `select question_message::text from ask_rewrites where ask_id = $1`, id).Scan(&message); err != nil {
			t.Fatalf("read the run's question: %v", err)
		}
		if message == nil {
			return ""
		}
		return *message
	}
	const (
		late   = "33333333-3333-4333-8333-333333333333"
		asked  = "44444444-4444-4444-8444-444444444444"
		closed = "55555555-5555-4555-8555-555555555555"
	)
	start(replaced)
	exec("end the first run", `update ask_rewrites set state = 'failed', reason = 'stopped', finished_at = now() where ask_id = $1`)
	start(newest)
	if err := ask(replaced, late); !errors.Is(err, ErrRunEnded) {
		t.Fatalf("the replaced run's question answered %v, want ErrRunEnded", err)
	}
	if got := named(); got != "" {
		t.Fatalf("the newest run names the question %q after the replaced run's, want none", got)
	}
	if err := ask(newest, asked); err != nil {
		t.Fatalf("the newest run's question: %v", err)
	}
	if got := named(); got != asked {
		t.Fatalf("the newest run names the question %q, want %s", got, asked)
	}
	exec("end the newest run", `update ask_rewrites set state = 'rewritten', finished_at = now() where ask_id = $1`)
	if err := ask(newest, closed); !errors.Is(err, ErrRunEnded) {
		t.Fatalf("the ended run's question answered %v, want ErrRunEnded", err)
	}
	if got := named(); got != asked {
		t.Fatalf("the ended run names the question %q, want still %s", got, asked)
	}
}

// A run whose heartbeat lapsed, which a read gives as stopped, writes nothing after that: no beat
// renews its heartbeat, its state reads failed, and its side question, its rewrite and its failure
// each fail and change nothing. The same write of a run whose heartbeat has not lapsed changes its
// row, so each case shows its refusal.
func TestARunWhoseHeartbeatLapsedWritesNothing(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	started := NewRewriting{AskedBy: alice, Original: model.TextWording{}, Bound: time.Hour}
	const message = "77777777-7777-4777-8777-777777777777"
	batch := func(write func(*store.WriteBatch)) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			write(b)
			return nil
		}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	n := 0
	for _, write := range []struct {
		name    string
		by      func(Rewriting) error
		refused error
	}{
		{"Beat", func(run Rewriting) error { return run.Beat(ctx, database.Pool) }, nil},
		{"QueueQuestion", func(run Rewriting) error {
			return batch(func(b *store.WriteBatch) { run.QueueQuestion(b, message) })
		}, ErrRunEnded},
		{"QueueRewritten", func(run Rewriting) error {
			return batch(func(b *store.WriteBatch) { run.QueueRewritten(b, time.Now()) })
		}, ErrRunEnded},
		{"Fail", func(run Rewriting) error {
			tx := beginLocked(t, database)
			defer func() { _ = tx.Rollback(ctx) }()
			if _, _, err := run.Fail(ctx, tx, "the model gave no rewrite"); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}, ErrNone},
	} {
		for _, lapsed := range []bool{true, false} {
			id := seedAsk(t, database, question(fmt.Sprintf("Who follows the %s, lapsed %v?", write.name, lapsed)))
			n++
			run := Rewriting{AskID: id, Run: fmt.Sprintf("1111%04d-1111-4111-8111-111111111111", n)}
			tx := beginLocked(t, database)
			if _, err := run.Start(ctx, tx, started); err != nil {
				t.Fatalf("start run %s: %v", run.Run, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if lapsed {
				if _, err := database.Pool.Exec(ctx, `
					update ask_rewrites set heartbeat_at = heartbeat_at - $2::interval, started_at = started_at - $2::interval
					where ask_id = $1`, id, fmt.Sprintf("%d seconds", rows.RewriteHeartbeatLapse/time.Second+1)); err != nil {
					t.Fatalf("date run %s's heartbeat back past the lapse: %v", run.Run, err)
				}
			}
			state, err := run.State(ctx, database.Pool)
			switch {
			case err != nil:
				t.Fatalf("read the state of run %s: %v", run.Run, err)
			case lapsed && state != model.RewriteFailed, !lapsed && state != model.RewriteRewriting:
				t.Fatalf("run %s, its heartbeat lapsed %v, reads %q", run.Run, lapsed, state)
			}
			var before, after string
			stored := func(into *string) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select row_to_json(r)::text from ask_rewrites r where ask_id = $1`, id).Scan(into); err != nil {
					t.Fatalf("read run %s: %v", run.Run, err)
				}
			}
			stored(&before)
			err = write.by(run)
			stored(&after)
			switch {
			case lapsed && !errors.Is(err, write.refused):
				t.Errorf("%s of run %s, whose heartbeat lapsed, answered %v, want %v", write.name, run.Run, err, write.refused)
			case lapsed && after != before:
				t.Errorf("%s of run %s, whose heartbeat lapsed, changed its row from %s to %s", write.name, run.Run, before, after)
			case !lapsed && err != nil:
				t.Errorf("%s of run %s, whose heartbeat has not lapsed: %v", write.name, run.Run, err)
			case !lapsed && after == before:
				t.Errorf("%s of run %s, whose heartbeat has not lapsed, changed nothing, so the case shows nothing", write.name, run.Run)
			}
		}
	}
}

// A run's start and first heartbeat are the time of the statement that starts it, not the start of
// its transaction: a press may wait for the run's row (LockRewrite) after its transaction began,
// and a heartbeat dated back past that wait could lapse before the run's first write. The
// transaction here waits a moment between its start and the run's start.
func TestARunStartsAtItsStatementNotItsTransaction(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows the start?"))
	run := Rewriting{AskID: id, Run: "11111111-1111-4111-8111-111111111111"}
	tx := beginLocked(t, database)
	defer func() { _ = tx.Rollback(ctx) }()
	var began time.Time
	if err := tx.QueryRow(ctx, `select now() from pg_sleep(0.2)`).Scan(&began); err != nil {
		t.Fatalf("wait in the run's transaction: %v", err)
	}
	startedAt, err := run.Start(ctx, tx, NewRewriting{AskedBy: alice, Original: model.TextWording{}, Bound: time.Hour})
	if err != nil {
		t.Fatalf("start run %s: %v", run.Run, err)
	}
	var heartbeatAt time.Time
	if err := tx.QueryRow(ctx, `select heartbeat_at from ask_rewrites where ask_id = $1`, id).Scan(&heartbeatAt); err != nil {
		t.Fatalf("read run %s's heartbeat: %v", run.Run, err)
	}
	if wait := startedAt.Sub(began); wait < 200*time.Millisecond || !heartbeatAt.Equal(startedAt) {
		t.Fatalf("run %s started %v after its transaction began, with its heartbeat at %v and its start at %v; want at least 200ms, both the same",
			run.Run, wait, heartbeatAt, startedAt)
	}
}
