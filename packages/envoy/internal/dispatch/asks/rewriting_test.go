package asks

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
