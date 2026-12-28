package storetest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnOwnerStepThatRestsOnTheRoleNeedsAReason sends one call in each way that the store has for an owner step.
func TestAnOwnerStepThatRestsOnTheRoleNeedsAReason(t *testing.T) {
	t.Parallel()
	database := Open(t)
	requests := Request(t, database)
	functions, err := readRoleFunctions(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	const function = "dispatch_ask_event_keys"
	const call = `select count(*) from public.` + function + `('{}'::text[])`
	read := func(ctx context.Context, q store.Queryer) error {
		var count int
		return q.QueryRow(ctx, call).Scan(&count)
	}
	inTx := func(ctx context.Context, pool *store.Pool, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, fn)
	}
	const unexplained, explained = store.OwnerReadsAccess, store.OwnerMaintainsDocumentAnchors
	ways := map[string]func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error{
		"AsOwner": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				return store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error { return read(ctx, tx) })
			})
		},
		"a batch in AsOwner": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				return store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error {
					batch := &pgx.Batch{}
					batch.Queue(call)
					return tx.SendBatch(ctx, batch).Close()
				})
			})
		},
		"AsOwnerIn a transaction": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				return store.AsOwnerIn(ctx, tx, rule, func(q store.Queryer) error { return read(ctx, q) })
			})
		},
		"AsOwnerIn a pool": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return store.AsOwnerIn(ctx, pool, rule, func(q store.Queryer) error { return read(ctx, q) })
		},
		"QueueAsOwner": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				batch := store.NewWriteBatch(ctx)
				store.QueueAsOwner(&batch, rule, func(b *store.WriteBatch) { b.Queue("", call) })
				return batch.Send(ctx, tx)
			})
		},
		"a last statement of QueueAsOwner": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				batch := store.NewWriteBatch(ctx)
				store.QueueAsOwner(&batch, rule, func(b *store.WriteBatch) {
					b.QueueLast("one", 1, func([]any) (string, string, []any) { return "", call, nil })
				})
				return batch.Send(ctx, tx)
			})
		},
		"QueueReadAsOwner": func(ctx context.Context, pool *store.Pool, rule store.OwnerRule) error {
			return inTx(ctx, pool, func(tx pgx.Tx) error {
				batch := &pgx.Batch{}
				if err := store.QueueReadAsOwner(ctx, tx, batch, rule, func(b *pgx.Batch) { b.Queue(call) }); err != nil {
					return err
				}
				return tx.SendBatch(ctx, batch).Close()
			})
		},
	}
	judge := func(t *testing.T, send func(ctx context.Context) error) ownerStepReport {
		t.Helper()
		own := &ownerSteps{}
		if err := send(context.WithValue(requestContext(t.Context()), ownOwnerStepsKey{}, own)); err != nil {
			t.Fatal(err)
		}
		return own.judge(functions)
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			report := judge(t, func(ctx context.Context) error { return way(ctx, requests.Pool, unexplained) })
			if len(report.faults) != 1 || !strings.Contains(report.faults[0], string(unexplained)) || !strings.Contains(report.faults[0], function) {
				t.Errorf("a step without a reason gives %q, want one fault that names its rule and %s", report.faults, function)
			}
			if report := judge(t, func(ctx context.Context) error { return way(ctx, requests.Pool, explained) }); report.calls != 1 || len(report.faults) != 0 {
				t.Errorf("a step with a reason gives %d calls and %q, want one call and no fault", report.calls, report.faults)
			}
			if report := judge(t, func(ctx context.Context) error { return way(ctx, database.Pool, unexplained) }); report.statements != 0 {
				t.Errorf("the server's own work counts as %d statements of an owner step, want none", report.statements)
			}
		})
	}
	if report := judge(t, func(ctx context.Context) error { return read(ctx, requests.Pool) }); report.statements != 0 {
		t.Errorf("a request's own call counts as %d statements of an owner step, want none", report.statements)
	}
	for call := range everyRowReasons {
		if !slices.Contains(functions.called, call.function) {
			t.Errorf("everyRowReasons names %s, which is no function that rests on the role", call.function)
		}
	}
}

func TestAFunctionThatCallsOneThatRestsOnTheRoleRestsOnItToo(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), Open(t)
	before, err := readRoleFunctions(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(before.called, "dispatch_request_role") || !slices.Contains(before.called, "dispatch_ask_event_keys") || len(before.triggers) != 0 {
		t.Fatalf("the schema gives %q and the trigger functions %q, want dispatch_request_role and dispatch_ask_event_keys, and no trigger function", before.called, before.triggers)
	}
	for _, create := range []string{
		`create function public.asks_through_another() returns bigint language sql as $$ select count(*) from public.dispatch_ask_event_keys('{}'::text[]) $$`,
		`create view public.asks_in_a_view as select public.asks_through_another() as held`,
		`create function public.asks_in_a_trigger() returns trigger language plpgsql as $$ begin perform public.asks_through_another(); return new; end $$`,
	} {
		if _, err := database.Pool.Exec(ctx, create); err != nil {
			t.Fatalf("%s: %v", create, err)
		}
	}
	after, err := readRoleFunctions(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"asks_through_another", "asks_in_a_view"} {
		if !slices.Contains(after.called, name) {
			t.Errorf("%s calls one that rests on the role, and the check does not name it: %q", name, after.called)
		}
	}
	if !slices.Equal(after.triggers, []string{"asks_in_a_trigger"}) {
		t.Errorf("the check names the trigger functions %q, want asks_in_a_trigger", after.triggers)
	}
	if faults := (&ownerSteps{}).judge(after).faults; len(faults) != 1 || !strings.Contains(faults[0], "asks_in_a_trigger") {
		t.Errorf("a trigger function that rests on the role gives %q, want one fault that names it", faults)
	}
}
