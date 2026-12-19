package docs

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// statementCounts is the count of each series of store.StatementDurationMetric registry holds, by
// its module and statement labels.
func statementCounts(t *testing.T, registry *metrics.Registry) map[[2]string]int64 {
	t.Helper()
	counts := map[[2]string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(store.StatementDurationMetric)), "\n") {
		rest, ok := strings.CutPrefix(line, store.StatementDurationMetric+"_count{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			t.Fatalf("read %q", line)
		}
		var key [2]string
		for pair := range strings.SplitSeq(labels, ",") {
			name, quoted, _ := strings.Cut(pair, "=")
			unquoted, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("read the labels of %q: %v", line, err)
			}
			switch name {
			case "module":
				key[0] = unquoted
			case "statement":
				key[1] = unquoted
			}
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read the count of %q: %v", line, err)
		}
		counts[key] = count
	}
	return counts
}

// Each of these defers a statement to a step the ledger runs once it has returned.
func queueAnExecStep(ledger *Ledger) error {
	return ledger.Queue(execStep("an exec step", "select 1 as ledger_exec_step_col"))
}

func queueAStepThatQueuesItself(ledger *Ledger) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("a step of its own", "select 1 as ledger_own_step_col")
		return nil
	})
}

func registerAnAfterWritesStep(ledger *Ledger) error {
	return ledger.AfterWrites(execStep("after the writes", "select 1 as after_writes_col"))
}

func writeInTheWritePhase(ctx context.Context, tx pgx.Tx) error {
	return writeExec(ctx, tx, "a write of the write phase", "select 1 as write_phase_col")
}

func sendAppendPlanOn(ctx context.Context, tx pgx.Tx, plan appendPlan) error {
	b := &store.Batch{}
	for _, statement := range plan.statements {
		statement.queue(b)
	}
	return b.Send(ctx, tx).Close()
}

// TestEveryDeferredDocsStatementKeepsItsQueueingOwner holds docs's rows of
// TestEveryDeferredStatementKeepsItsQueueingOwner (package store): each way a statement enters
// docs's append plan or is deferred by a ledger is named by the function that put it there, not by
// the write layer that carries it (write, writeExec, execStep, writeStatement, *appendPlan,
// (*Ledger).Queue, AfterWrites) nor the step runner that sends it (runQueue, runAfterWrites). An
// append's insert and owed update are appendWrites', on a ledger's write phase and on a batch its
// caller sends (the room's own path, writeStatement.queue); its pending and ask authors'
// statements are queuePendingAuthors' and queueAskAuthors'; markSettlementPending's statement is
// its own in a joined ledger and in a transaction no ledger queues (store.RunWrite); a step queued
// through (*Ledger).Queue is its queuer's, whether execStep or the step's own frame queues it; a
// step registered through AfterWrites is its registrar's; and a write made while the write phase
// builds its batch is its writer's.
func TestEveryDeferredDocsStatementKeepsItsQueueingOwner(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	registry := metrics.New()
	service.store.Pool.ObserveStatements(registry)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}

	type owned struct {
		function string
		sql      string
	}
	// inTransaction runs run in a transaction it rolls back, and holds each statement of want to one
	// new observation under its function in module docs.
	inTransaction := func(t *testing.T, run func(tx pgx.Tx) []owned) {
		t.Helper()
		before := statementCounts(t, registry)
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		want := run(tx)
		after := statementCounts(t, registry)
		for _, row := range want {
			key := [2]string{"docs", row.function + "/" + store.StatementFingerprint(row.sql)}
			if diff := after[key] - before[key]; diff != 1 {
				t.Errorf("observations of %q under %s = %d, want 1 (all=%v)", row.sql, row.function, diff, after)
			}
		}
	}
	must := func(t *testing.T, what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	appendUpdate := []BrowserUpdate{{Update: []byte{0}, ContentChanged: true}}
	planned := func(plan appendPlan) []owned {
		var rows []owned
		for _, statement := range plan.statements {
			rows = append(rows, owned{"(*PgVersioned).appendWrites", statement.sql})
		}
		return rows
	}

	t.Run("an append plan on a joined ledger's write phase", func(t *testing.T) {
		inTransaction(t, func(tx pgx.Tx) []owned {
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			plan, err := NewPgVersioned(service.store).appendWrites(joined, tx, tx, artifactID, 1000, appendUpdate, true)
			must(t, "plan the append", err)
			if len(plan.statements) != 2 {
				t.Fatalf("the append plans %d statements, want its insert and its owed update", len(plan.statements))
			}
			must(t, "queue the append", plan.send(joined, tx))
			must(t, "queue the pending authors", upsertPendingAuthors(joined, tx, artifactID, pendingAuthorsAt(map[string]model.Actor{actorKey(alice): alice}, 1001)))
			must(t, "queue the ask authors", recordAskAuthors(joined, tx, artifactID, map[string]model.Actor{"owners-block": alice}))
			must(t, "run the write phase", ledger.runQueue(joined, nil))
			return append(planned(plan),
				owned{"queuePendingAuthors", pendingAuthorsSQL(t, artifactID, alice)},
				owned{"queueAskAuthors", askAuthorsStatement})
		})
	})

	t.Run("an append plan on a batch its caller sends", func(t *testing.T) {
		inTransaction(t, func(tx pgx.Tx) []owned {
			plan, err := NewPgVersioned(service.store).appendWrites(ctx, tx, tx, artifactID, 1000, appendUpdate, true)
			must(t, "plan the append", err)
			must(t, "send the append", sendAppendPlanOn(ctx, tx, plan))
			return planned(plan)
		})
	})

	settlementPending, err := settlementPendingStatement([]string{artifactID}, nil, false, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("markSettlementPending in a joined ledger and in a transaction no ledger queues", func(t *testing.T) {
		inTransaction(t, func(tx pgx.Tx) []owned {
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			must(t, "queue the mark", markSettlementPending(joined, tx, []string{artifactID}, nil, false, false, nil, false))
			must(t, "run the write phase", ledger.runQueue(joined, nil))
			return []owned{{"markSettlementPending", settlementPending.sql}}
		})
		inTransaction(t, func(tx pgx.Tx) []owned {
			must(t, "mark at once", markSettlementPending(ctx, tx, []string{artifactID}, nil, false, false, nil, false))
			return []owned{{"markSettlementPending", settlementPending.sql}}
		})
	})

	t.Run("steps queued, registered after the writes, and written in the write phase", func(t *testing.T) {
		inTransaction(t, func(tx pgx.Tx) []owned {
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			must(t, "queue an exec step", queueAnExecStep(ledger))
			must(t, "queue a step of its own", queueAStepThatQueuesItself(ledger))
			must(t, "register a step after the writes", registerAnAfterWritesStep(ledger))
			must(t, "run the write phase", ledger.runQueue(joined, func(ctx context.Context) error {
				return writeInTheWritePhase(ctx, tx)
			}))
			must(t, "run the steps after the writes", ledger.runAfterWrites(joined))
			return []owned{
				{"queueAnExecStep", "select 1 as ledger_exec_step_col"},
				{"queueAStepThatQueuesItself", "select 1 as ledger_own_step_col"},
				{"registerAnAfterWritesStep", "select 1 as after_writes_col"},
				{"writeInTheWritePhase", "select 1 as write_phase_col"},
			}
		})
	})
}

// pendingAuthorsSQL is the statement queuePendingAuthors queues for alice's pending authorship of
// artifactID.
func pendingAuthorsSQL(t *testing.T, artifactID string, alice model.Actor) string {
	t.Helper()
	statement, err := pendingAuthorsStatement(artifactID, pendingAuthorsAt(map[string]model.Actor{actorKey(alice): alice}, 1001))
	if err != nil {
		t.Fatal(err)
	}
	return statement.sql
}
