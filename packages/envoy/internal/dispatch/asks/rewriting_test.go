package asks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
