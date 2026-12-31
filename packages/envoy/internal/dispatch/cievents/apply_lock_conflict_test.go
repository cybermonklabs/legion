package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var lockConflicts = []struct{ name, code string }{
	{"deadlock_detected", pgerrcode.DeadlockDetected},
	{"serialization_failure", pgerrcode.SerializationFailure},
	{"lock_not_available", pgerrcode.LockNotAvailable},
	{"query_canceled by a statement timeout", pgerrcode.QueryCanceled},
}

func raising(code string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, fmt.Sprintf(`do $$ begin raise exception 'the injected %s' using errcode = '%s'; end $$`, code, code))
		return err
	}
}

func failingFirst(effect string, calls *handlerCalls, fail func(context.Context, pgx.Tx) error) Handler {
	return Handler{Kind: fakeKind, Effect: effect, Version: 1, Apply: func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
		first := !slices.ContainsFunc(calls.all(), func(seen Message) bool { return seen.ID == msg.ID })
		calls.add(msg)
		if first {
			return Applied{}, fail(ctx, tx)
		}
		return Applied{}, nil
	}}
}

func applyAlone(t *testing.T, pool *store.Pool, registry *Registry, raw Raw) (Result, error) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := ApplyAlone(ctx, tx, registry, raw)
	if err != nil {
		return result, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the message applied alone: %v", err)
	}
	return result, nil
}

func claimsOf(t *testing.T, pool *store.Pool, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from applied_deliveries where delivery_id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("count the claims of %s: %v", id, err)
	}
	return n
}

var lockConflictForms = []struct {
	name string
	wrap func(error) error
}{
	{"as Postgres returned it", func(err error) error { return err }},
	{"in a handler's ErrPoison", func(err error) error { return fmt.Errorf("%w: %w", ErrPoison, err) }},
}

// A message whose apply Postgres ends with a lock conflict (deadlock_detected 40P01,
// serialization_failure 40001, lock_not_available 55P03, or query_canceled 57014 while the
// caller's context lives) is handed back on every path that applies it, and applies when it comes
// again, whether the handler returns the error as Postgres returned it or in its ErrPoison. Applied
// alone (ApplyAlone, a message delivered 5 times), ApplyAlone returns the error, so the intake rolls
// its transaction back and does not acknowledge the message, and nothing is parked or claimed. In a
// batch (ApplyBatch), ApplyBatch returns it. Replayed from a parked row (Replayer.Batch), the batch
// returns it and the row stays as it was. Mutants: ApplyAlone parks every error of its apply (each
// alone case parks the message poison; fails); a handler's ErrPoison read before the lock conflict
// (each case in ErrPoison parks the message poison; fails).
func TestALockConflictHandsTheMessageBackOnEveryPath(t *testing.T) {
	t.Parallel()
	for _, conflict := range lockConflicts {
		t.Run(conflict.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := t.Context()
			for f, form := range lockConflictForms {
				t.Run(form.name, func(t *testing.T) {
					registry := NewRegistry(failingFirst("ci_fake_conflicted", &handlerCalls{}, func(ctx context.Context, tx pgx.Tx) error {
						return form.wrap(raising(conflict.code)(ctx, tx))
					}))

					t.Run("ApplyAlone", func(t *testing.T) {
						seq, id := uint64(10*f+1), fmt.Sprintf("delivery-alone-%d", f)
						raw := deliveryRaw(t, fakeKind, applyEpoch, seq, id, `{}`)
						result, err := applyAlone(t, pool, registry, raw)
						if !store.ReadSQLState(err).Is(conflict.code) || result.Parked != "" {
							t.Errorf("the apply alone that %s ended = %+v, %v; want SQLSTATE %s returned, so the intake hands the message back, and nothing parked",
								conflict.name, result, err, conflict.code)
						}
						if row, ok := readParked(t, pool, applyEpoch, seq); ok {
							t.Errorf("the message applied alone that %s ended is parked: %+v", conflict.name, row)
						}
						if n := claimsOf(t, pool, id); n != 0 {
							t.Errorf("the message handed back holds %d claims, want none", n)
						}
						result, err = applyAlone(t, pool, registry, raw)
						if err != nil || result.Parked != "" || result.Refused != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
							t.Errorf("the message delivered again and applied alone = %+v, %v; want it applied and acknowledged", result, err)
						}
						if n := claimsOf(t, pool, id); n != 1 {
							t.Errorf("the message applied when delivered again holds %d claims, want its one", n)
						}
					})

					t.Run("ApplyBatch", func(t *testing.T) {
						seq := uint64(10*f + 2)
						raw := deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-batch-%d", f), `{}`)
						tx, err := pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						_, err = ApplyBatch(ctx, tx, registry, []Raw{raw})
						_ = tx.Rollback(ctx)
						if !store.ReadSQLState(err).Is(conflict.code) {
							t.Errorf("the batch that %s ended = %v; want SQLSTATE %s returned, so the intake hands the batch back", conflict.name, err, conflict.code)
						}
						if row, ok := readParked(t, pool, applyEpoch, seq); ok {
							t.Errorf("the message in a batch that %s ended is parked: %+v", conflict.name, row)
						}
						if results := applyCommitted(t, pool, registry, raw); results[0].Parked != "" || len(results[0].Applied) != 1 {
							t.Errorf("the batch delivered again = %+v; want its message applied", results[0])
						}
					})

					t.Run("Replayer.Batch", func(t *testing.T) {
						seq := uint64(10*f + 3)
						raw := deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-replay-%d", f), `{}`)
						if results := applyCommitted(t, pool, NewRegistry(), raw); results[0].Parked != ParkedNoHandler {
							t.Fatalf("the message with no handler = %+v, want it parked no_handler", results[0])
						}
						replayer := NewReplayer(registry, nil)
						if _, err := replayer.Batch(ctx, pool, time.Now()); !store.ReadSQLState(err).Is(conflict.code) {
							t.Errorf("the replay that %s ended = %v; want SQLSTATE %s returned and the row left as it was", conflict.name, err, conflict.code)
						}
						if row, ok := readParked(t, pool, applyEpoch, seq); !ok || row.reason != ParkedNoHandler || row.attempts != 0 {
							t.Errorf("after the replay that %s ended the row is %+v (held %t), want no_handler with no attempt", conflict.name, row, ok)
						}
						outcome, err := replayer.Batch(ctx, pool, time.Now())
						if err != nil || outcome.Applied[fakeKind] != 1 {
							t.Errorf("the next replay = %+v, %v; want the row applied", outcome, err)
						}
						if row, ok := readParked(t, pool, applyEpoch, seq); ok {
							t.Errorf("the replayed row is still parked: %+v", row)
						}
					})
				})
			}
		})
	}
}

// A message applied alone (ApplyAlone) is still parked poison with its error, and acknowledged, for
// every error of its apply that is no lock conflict: a handler's ErrPoison, a write Postgres refused
// with a data (22P02) or an integrity (23505) error, an exception a statement raised (P0001), and an
// error of the handler's own. Mutant: ApplyAlone hands back every error of its apply (none of them
// is parked; fails).
func TestAMessageAppliedAloneIsParkedPoisonForAnyErrorButALockConflict(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for i, c := range []struct {
		name, want string
		fail       func(context.Context, pgx.Tx) error
	}{
		{"a handler's ErrPoison", "the injected poison", func(context.Context, pgx.Tx) error {
			return fmt.Errorf("%w: the injected poison", ErrPoison)
		}},
		{"data_exception", pgerrcode.InvalidTextRepresentation, raising(pgerrcode.InvalidTextRepresentation)},
		{"integrity_constraint_violation", pgerrcode.UniqueViolation, raising(pgerrcode.UniqueViolation)},
		{"raise_exception", pgerrcode.RaiseException, raising(pgerrcode.RaiseException)},
		{"an error of the handler's own", "the injected failure", func(context.Context, pgx.Tx) error {
			return errors.New("the injected failure")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			seq := uint64(10 + i)
			registry := NewRegistry(failingFirst("ci_fake_failing", &handlerCalls{}, c.fail))
			result, err := applyAlone(t, pool, registry, deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-%d", seq), `{}`))
			if err != nil || result.Parked != ParkedPoison || result.Outcome != Acknowledge {
				t.Errorf("the apply alone that %s ended = %+v, %v; want it parked poison and acknowledged", c.name, result, err)
			}
			if row, ok := readParked(t, pool, applyEpoch, seq); !ok || row.reason != ParkedPoison || !strings.Contains(row.errText, c.want) {
				t.Errorf("the parked row = %+v (held %t), want poison with %q in its error", row, ok, c.want)
			}
		})
	}
}

// A message applied alone (ApplyAlone) whose write waits behind a row another transaction holds is
// handed back when the statement_timeout its handler set ends that write's wait (query_canceled
// 57014 while the caller's context lives): ApplyAlone returns the timeout the write met and parks
// nothing, and the message, delivered again once the row is free, applies. A wait the caller's own
// context ends is no statement timeout: ApplyAlone returns an error and parks nothing, and the
// message applies when it is delivered again. Mutant: ApplyAlone parks a statement timeout (the
// first case parks the message poison; fails).
func TestAWriteBehindAHeldRowIsHandedBackWhenItsWaitEnds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		cancel bool
	}{{"by its statement_timeout", false}, {"by the caller's context", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := t.Context()
			if _, err := pool.Exec(ctx, `create table ci_fake_held (key text primary key, applies int not null)`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into ci_fake_held (key, applies) values ('held', 0)`); err != nil {
				t.Fatal(err)
			}
			var writes []error
			registry := NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_held", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
					if !c.cancel {
						if _, err := tx.Exec(ctx, `set local statement_timeout = '1s'`); err != nil {
							return Applied{}, err
						}
					}
					_, err := tx.Exec(ctx, `update ci_fake_held set applies = applies + 1 where key = 'held'`)
					writes = append(writes, err)
					return Applied{}, err
				}})
			raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-held", `{}`)

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `select 1 from ci_fake_held where key = 'held' for update`); err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			pid := tx.Conn().PgConn().PID()
			applyCtx, cancel := context.WithCancel(ctx)
			type answer struct {
				result Result
				err    error
			}
			answered := make(chan answer, 1)
			worked := make(chan struct{})
			defer func() { cancel(); <-worked }()
			go func() {
				defer close(worked)
				result, err := ApplyAlone(applyCtx, tx, registry, raw)
				answered <- answer{result, err}
			}()
			if c.cancel {
				if early, ok := storetest.WaitForQueuedBehind(t, holder, pid, answered); ok {
					t.Fatalf("ApplyAlone answered %+v, %v before its write queued behind the held row", early.result, early.err)
				}
				cancel()
			}
			got := testwait.Receive(t, "ApplyAlone to answer", answered)
			switch {
			case c.cancel && (got.err == nil || got.result.Parked != ""):
				t.Errorf("the apply alone whose caller left = %+v, %v; want an error and nothing parked", got.result, got.err)
			case !c.cancel && (len(writes) != 1 || !store.ReadSQLState(writes[0]).Is(pgerrcode.QueryCanceled) || !errors.Is(got.err, writes[0]) || got.result.Parked != ""):
				t.Errorf("the apply alone whose write behind the held row answered %v = %+v, %v; want that write's SQLSTATE %s returned, so the intake hands the message back, and nothing parked",
					writes, got.result, got.err, pgerrcode.QueryCanceled)
			}
			if got.err == nil {
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the message applied alone: %v", err)
				}
			}
			_ = tx.Rollback(context.WithoutCancel(ctx))
			if row, ok := readParked(t, pool, applyEpoch, 1); ok {
				t.Errorf("the message whose wait ended %s is parked: %+v", c.name, row)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			result, err := applyAlone(t, pool, registry, raw)
			if err != nil || result.Parked != "" || result.Refused != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
				t.Errorf("the message delivered again once the row is free = %+v, %v; want it applied and acknowledged", result, err)
			}
			var applies int
			if err := pool.QueryRow(ctx, `select applies from ci_fake_held where key = 'held'`).Scan(&applies); err != nil {
				t.Fatal(err)
			}
			if applies != 1 {
				t.Errorf("the held row was written %d times, want once, by the delivery that applied", applies)
			}
		})
	}
}

// A 57014 that an apply alone (ApplyAlone) answers once the caller's own context has ended is no
// statement timeout and keeps the handling every such error of an apply alone has: ApplyAlone takes
// the park, whose rollback the ended context refuses, so it returns the context's end, not the
// 57014, and parks nothing. Mutant: every 57014 read as a lock conflict, whatever the context (the
// 57014 is returned; fails).
func TestAQueryCanceledOnceTheCallerLeftIsNoLockConflict(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	applyCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	registry := NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_canceled", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) {
			cancel()
			return Applied{}, canceled
		}})
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	result, err := ApplyAlone(applyCtx, tx, registry, deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-canceled", `{}`))
	if !errors.Is(err, context.Canceled) || errors.Is(err, canceled) || result.Parked != "" {
		t.Errorf("the apply alone that answered %s once its caller left = %+v, %v; want the context's end returned, not the %s, and nothing parked", pgerrcode.QueryCanceled,
			result, err, pgerrcode.QueryCanceled)
	}
	_ = tx.Rollback(t.Context())
	if row, ok := readParked(t, pool, applyEpoch, 1); ok {
		t.Errorf("the message whose apply answered %s once its caller left is parked: %+v", pgerrcode.QueryCanceled, row)
	}
}

// A parked row whose handler answers a lock conflict inside RetryLater is never parked poison, not
// even at the attempt the replay parks a row that waited MaxReplayAttempts times: the batch returns
// the conflict, and the row keeps its reason, its attempts and its wait. Live, RetryLater hands the
// message back whatever it holds, so no apply parks it. Mutant: the replay's retry taken before the
// lock conflict is read (the row at the cap is parked poison; fails).
func TestALockConflictInARetryLaterNeverParksARowAtTheAttemptCap(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-waiting", `{}`)
	if results := applyCommitted(t, pool, NewRegistry(), raw); results[0].Parked != ParkedNoHandler {
		t.Fatalf("the message with no handler = %+v, want it parked no_handler", results[0])
	}
	if _, err := pool.Exec(ctx, `update ci_event_parked set attempts = $1 where stream_epoch = $2 and stream_seq = $3`,
		MaxReplayAttempts, applyEpoch, 1); err != nil {
		t.Fatal(err)
	}
	before, _ := readParked(t, pool, applyEpoch, 1)
	replayer := NewReplayer(NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_waiting", Version: 1,
		Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
			return Applied{}, fmt.Errorf("%w: %w", RetryLater, raising(pgerrcode.DeadlockDetected)(ctx, tx))
		}}), nil)
	outcome, err := replayer.Batch(ctx, pool, time.Now())
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || outcome.Poisoned != 0 {
		t.Errorf("the replay of the row at the attempt cap whose handler answered a deadlock in RetryLater = %+v, %v; want SQLSTATE %s returned and nothing poisoned",
			outcome, err, pgerrcode.DeadlockDetected)
	}
	after, ok := readParked(t, pool, applyEpoch, 1)
	if !ok || after != before {
		t.Errorf("the row at the attempt cap is now %+v (held %t), want %+v: the batch rolls back, leaving it as it was", after, ok, before)
	}
}

// A message whose handler answers a lock conflict inside Held is handed back, not parked, whether
// the message can be held or not: the message that cannot be held is no poison message, since its
// handler held nothing, and the one that can is no held message, since the conflict ended its
// writes. Mutant: Held read before the lock conflict (both cases park the message poison; fails).
func TestALockConflictInAHeldAnswerIsHandedBack(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for i, c := range []struct {
		name    string
		canHold bool
	}{{"a message that can be held", true}, {"a message that cannot", false}} {
		t.Run(c.name, func(t *testing.T) {
			seq := uint64(20 + i)
			registry := NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_held_conflict", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
					return Applied{}, fmt.Errorf("%w: %w", Held, raising(pgerrcode.DeadlockDetected)(ctx, tx))
				}})
			raw := deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-held-%d", seq), `{}`)
			if !c.canHold {
				raw.CanHold, raw.Hold = nil, nil
			}
			result, err := applyAlone(t, pool, registry, raw)
			if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || result.Parked != "" {
				t.Errorf("the apply alone whose handler answered a deadlock in Held = %+v, %v; want SQLSTATE %s returned and nothing parked", result, err, pgerrcode.DeadlockDetected)
			}
			if row, ok := readParked(t, pool, applyEpoch, seq); ok {
				t.Errorf("the message whose handler answered a deadlock in Held is parked: %+v", row)
			}
		})
	}
}

// A lock conflict a handler joined another PostgreSQL error in front of — the 25P02 a statement run
// after the conflict ended answers — is read too, so the message is handed back and nothing is
// parked: the intake reads every PostgreSQL error of the tree, where errors.As reads the first of
// them alone. Applied alone (ApplyAlone) the message is handed back and applies when it comes
// again; replayed (Replayer.Batch) the batch returns the error and leaves the row as it was.
// Mutant: the conflict read from the first PostgreSQL error of the tree alone (the message applied
// alone is parked poison and the replayed row is poisoned; fails).
func TestALockConflictJoinedBehindAnotherErrorIsHandedBack(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	aborted := &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.InFailedSQLTransaction,
		Message: "current transaction is aborted, commands ignored until end of transaction block"}
	joining := func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(aborted, fmt.Errorf("%w: %w", ErrPoison, raising(pgerrcode.DeadlockDetected)(ctx, tx)))
	}

	t.Run("ApplyAlone", func(t *testing.T) {
		raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-joined-alone", `{}`)
		registry := NewRegistry(failingFirst("ci_fake_joined", &handlerCalls{}, joining))
		result, err := applyAlone(t, pool, registry, raw)
		if !store.ReadSQLState(err).Is(pgerrcode.InFailedSQLTransaction) || result.Parked != "" {
			t.Errorf("the apply alone whose handler joined a %s in front of a deadlock = %+v, %v; want the error returned, its first SQLSTATE %s, and nothing parked", pgerrcode.InFailedSQLTransaction,
				result, err, pgerrcode.InFailedSQLTransaction)
		}
		if row, ok := readParked(t, pool, applyEpoch, 1); ok {
			t.Errorf("the message whose handler joined a %s in front of a deadlock is parked: %+v", pgerrcode.InFailedSQLTransaction, row)
		}
		if n := claimsOf(t, pool, "delivery-joined-alone"); n != 0 {
			t.Errorf("the message handed back holds %d claims, want none", n)
		}
		result, err = applyAlone(t, pool, registry, raw)
		if err != nil || result.Parked != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
			t.Errorf("the message delivered again and applied alone = %+v, %v; want it applied and acknowledged", result, err)
		}
	})

	t.Run("Replayer.Batch", func(t *testing.T) {
		raw := deliveryRaw(t, fakeKind, applyEpoch, 2, "delivery-joined-replay", `{}`)
		if results := applyCommitted(t, pool, NewRegistry(), raw); results[0].Parked != ParkedNoHandler {
			t.Fatalf("the message with no handler = %+v, want it parked no_handler", results[0])
		}
		before, _ := readParked(t, pool, applyEpoch, 2)
		replayer := NewReplayer(NewRegistry(failingFirst("ci_fake_joined_replay", &handlerCalls{}, joining)), nil)
		outcome, err := replayer.Batch(ctx, pool, time.Now())
		if !store.ReadSQLState(err).Is(pgerrcode.InFailedSQLTransaction) || outcome.Poisoned != 0 {
			t.Errorf("the replay whose handler joined a %s in front of a deadlock = %+v, %v; want the error returned and nothing poisoned", pgerrcode.InFailedSQLTransaction, outcome, err)
		}
		after, ok := readParked(t, pool, applyEpoch, 2)
		if !ok || after != before {
			t.Errorf("the replayed row is now %+v (held %t), want %+v: the batch rolls back, leaving it as it was", after, ok, before)
		}
	})
}

// A parked delivery whose handler answers a lock conflict inside NeedsMessage is neither published
// again nor parked poison, not even at the attempt the replay parks a row that waited
// MaxReplayAttempts times: the batch returns the conflict and the row keeps its reason, its
// attempts and its wait. Mutant: the replay's NeedsMessage taken before the lock conflict is read
// (the row is published again and its parked row deleted; fails).
func TestALockConflictInANeedsMessageNeverRepublishesARowAtTheAttemptCap(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-needing", `{}`)
	if results := applyCommitted(t, pool, NewRegistry(), raw); results[0].Parked != ParkedNoHandler {
		t.Fatalf("the message with no handler = %+v, want it parked no_handler", results[0])
	}
	if _, err := pool.Exec(ctx, `update ci_event_parked set attempts = $1 where stream_epoch = $2 and stream_seq = $3`,
		MaxReplayAttempts, applyEpoch, 1); err != nil {
		t.Fatal(err)
	}
	before, _ := readParked(t, pool, applyEpoch, 1)
	var published []contracts.Envelope
	replayer := NewReplayer(NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_needing", Version: 1,
		Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
			return Applied{}, fmt.Errorf("%w: %w", NeedsMessage, raising(pgerrcode.DeadlockDetected)(ctx, tx))
		}}), func(_ context.Context, item contracts.Envelope) error {
		published = append(published, item)
		return nil
	})
	outcome, err := replayer.Batch(ctx, pool, time.Now())
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || outcome.Poisoned != 0 || outcome.Republished != 0 || len(published) != 0 {
		t.Errorf("the replay of the row at the attempt cap whose handler answered a deadlock in NeedsMessage = %+v, %v, %d published; want SQLSTATE %s returned, nothing poisoned and nothing published",
			outcome, err, len(published), pgerrcode.DeadlockDetected)
	}
	after, ok := readParked(t, pool, applyEpoch, 1)
	if !ok || after != before {
		t.Errorf("the row at the attempt cap is now %+v (held %t), want %+v: the batch rolls back, leaving it as it was", after, ok, before)
	}
}

// A statement a cancel request ends while the caller's context lives answers 57014, as one the
// statement_timeout in force ends does, and is handed back, not parked. The handler cancels its own
// backend, so the 57014 is a cancel request's and no timeout's, and nothing but the error text,
// which lc_messages translates, says so. Mutant: a 57014 read as a lock conflict only where the
// error text names a statement timeout (the message is parked poison; fails).
func TestAStatementACancelRequestEndsIsHandedBack(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-cancel-request", `{}`)
	var ended []error
	registry := NewRegistry(failingFirst("ci_fake_cancel_request", &handlerCalls{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_cancel_backend(pg_backend_pid())`)
		ended = append(ended, err)
		return err
	}))
	result, err := applyAlone(t, pool, registry, raw)
	if len(ended) != 1 || !store.ReadSQLState(ended[0]).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the handler's own cancel request ended its statement with %v; want one %s", ended, pgerrcode.QueryCanceled)
	}
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || result.Parked != "" {
		t.Errorf("the apply alone a cancel request ended = %+v, %v; want SQLSTATE %s returned, so the intake hands the message back, and nothing parked",
			result, err, pgerrcode.QueryCanceled)
	}
	if row, ok := readParked(t, pool, applyEpoch, 1); ok {
		t.Errorf("the message a cancel request ended is parked: %+v", row)
	}
	result, err = applyAlone(t, pool, registry, raw)
	if err != nil || result.Parked != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
		t.Errorf("the message delivered again and applied alone = %+v, %v; want it applied and acknowledged", result, err)
	}
}

// The error that ended an apply decides it, not another the tree holds from an earlier statement
// the handler recovered from. A current integrity error (23505) with a recovered deadlock kept as
// context is poison: Postgres refuses that write on every delivery, so the message applied alone is
// parked, although the tree also holds a conflict. Mutant: a conflict anywhere in the tree read as
// a lock conflict, whatever ended the apply (the message is handed back; fails).
func TestACurrentIntegrityErrorBesideARecoveredConflictIsParkedPoison(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	recovered := &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.DeadlockDetected, Message: "an earlier deadlock the handler recovered from"}
	registry := NewRegistry(failingFirst("ci_fake_integrity", &handlerCalls{}, func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(raising(pgerrcode.UniqueViolation)(ctx, tx), fmt.Errorf("recovered earlier: %w", recovered))
	}))
	result, err := applyAlone(t, pool, registry, deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-integrity", `{}`))
	if err != nil || result.Parked != ParkedPoison || result.Outcome != Acknowledge {
		t.Errorf("the apply alone whose current error is a %s, with a recovered deadlock = %+v, %v; want it parked poison and acknowledged", pgerrcode.UniqueViolation,
			result, err)
	}
	if row, ok := readParked(t, pool, applyEpoch, 1); !ok || row.reason != ParkedPoison || !strings.Contains(row.errText, pgerrcode.UniqueViolation) {
		t.Errorf("the parked row = %+v (held %t), want poison with the %s in its error", row, ok, pgerrcode.UniqueViolation)
	}
}

// The mirror: a current deadlock with a recovered integrity error kept as context is handed back,
// since the error that ended the apply is the conflict and the 23505 says nothing about this
// delivery. Mutant: an integrity error anywhere in the tree parks it, whatever ended the apply (the
// message is parked poison; fails).
func TestACurrentConflictBesideARecoveredIntegrityErrorIsHandedBack(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	recovered := &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.UniqueViolation, Message: "an earlier unique violation the handler recovered from"}
	registry := NewRegistry(failingFirst("ci_fake_current_conflict", &handlerCalls{}, func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(raising(pgerrcode.DeadlockDetected)(ctx, tx), fmt.Errorf("recovered earlier: %w", recovered))
	}))
	raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-current-conflict", `{}`)
	result, err := applyAlone(t, pool, registry, raw)
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || result.Parked != "" {
		t.Errorf("the apply alone whose current error is a deadlock, with a recovered %s = %+v, %v; want SQLSTATE %s returned and nothing parked", pgerrcode.UniqueViolation,
			result, err, pgerrcode.DeadlockDetected)
	}
	if row, ok := readParked(t, pool, applyEpoch, 1); ok {
		t.Errorf("the message whose current error is a deadlock is parked: %+v", row)
	}
	result, err = applyAlone(t, pool, registry, raw)
	if err != nil || result.Parked != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
		t.Errorf("the message delivered again and applied alone = %+v, %v; want it applied and acknowledged", result, err)
	}
}

type asPgError struct{ err *pgconn.PgError }

func (e asPgError) Error() string { return "a handler's own error: " + e.err.Error() }

func (e asPgError) As(target any) bool {
	into, ok := target.(**pgconn.PgError)
	if ok {
		*into = e.err
	}
	return ok
}

// A lock conflict an error answers through an As method of its own, holding it in no Unwrap, is
// read like one the error wraps, so the message is handed back and applies when it comes again.
// Mutant: each node of the tree read by its concrete type alone (the message is parked poison;
// fails).
func TestALockConflictAnAsMethodAnswersIsHandedBack(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	conflict := asPgError{err: &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.DeadlockDetected, Message: "deadlock detected"}}
	registry := NewRegistry(failingFirst("ci_fake_as", &handlerCalls{}, func(context.Context, pgx.Tx) error {
		return fmt.Errorf("%w: %w", ErrPoison, conflict)
	}))
	raw := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-as", `{}`)
	result, err := applyAlone(t, pool, registry, raw)
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || result.Parked != "" {
		t.Errorf("the apply alone whose handler answered a deadlock through an As method = %+v, %v; want SQLSTATE %s returned and nothing parked",
			result, err, pgerrcode.DeadlockDetected)
	}
	if row, ok := readParked(t, pool, applyEpoch, 1); ok {
		t.Errorf("the message whose handler answered a deadlock through an As method is parked: %+v", row)
	}
	result, err = applyAlone(t, pool, registry, raw)
	if err != nil || result.Parked != "" || result.Outcome != Acknowledge || len(result.Applied) != 1 {
		t.Errorf("the message delivered again and applied alone = %+v, %v; want it applied and acknowledged", result, err)
	}
}

// A parked repair answer whose handler answers a lock conflict inside NeedsMessage is left as it
// was at the attempt cap too. A repair answer is never published again, so the replay would hold it
// by its retry, which parks it poison at the cap; only the conflict read before every branch keeps
// the row. Mutant: the replay's NeedsMessage taken before the lock conflict is read (the row at the
// cap is parked poison; fails).
func TestALockConflictInARepairAnswersNeedsMessageLeavesTheRowAtTheAttemptCap(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	answer := rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: 9501, Need: "4", HeadSHA: strings.Repeat("a", 40),
		Reason: contracts.RepairUnresolved, Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(`{"id":9501}`),
	}, 1))
	if results := applyCommitted(t, pool, NewRegistry(), answer); results[0].Parked != ParkedNoHandler {
		t.Fatalf("the repair answer with no handler = %+v, want it parked no_handler", results[0])
	}
	if _, err := pool.Exec(ctx, `update ci_event_parked set attempts = $1 where stream_epoch = $2 and stream_seq = $3`,
		MaxReplayAttempts, testEpoch, 1); err != nil {
		t.Fatal(err)
	}
	before, _ := readParked(t, pool, testEpoch, 1)
	var published []contracts.Envelope
	replayer := NewReplayer(NewRegistry(Handler{Kind: contracts.GithubCheckRun, Effect: "ci_fake_repair_needing", Version: 1,
		Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
			return Applied{}, fmt.Errorf("%w: %w", NeedsMessage, raising(pgerrcode.DeadlockDetected)(ctx, tx))
		}}), func(_ context.Context, item contracts.Envelope) error {
		published = append(published, item)
		return nil
	})
	outcome, err := replayer.Batch(ctx, pool, time.Now())
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || outcome.Poisoned != 0 || len(published) != 0 {
		t.Errorf("the replay of the parked repair answer at the attempt cap = %+v, %v, %d published; want SQLSTATE %s returned, nothing poisoned and nothing published",
			outcome, err, len(published), pgerrcode.DeadlockDetected)
	}
	after, ok := readParked(t, pool, testEpoch, 1)
	if !ok || after != before {
		t.Errorf("the repair answer's row at the attempt cap is now %+v (held %t), want %+v: the batch rolls back, leaving it as it was", after, ok, before)
	}
}

// A message whose Raw has ParkLockConflict set (the intake sets it on a delivery applied alone once
// the stream has held the message an hour) is parked lock_conflict when a lock conflict ends its
// apply alone, and committed with none of its writes, so the server can drop it; the replayer
// applies it once the conflict has ended. The same message applied in a batch is handed back, not
// parked. Mutants: ApplyAlone returns the conflict whatever ParkLockConflict says (nothing is
// parked; fails); the replayer reads no_handler rows alone (the row stays parked; fails).
func TestALockConflictOnTheParkingDeliveryIsParkedForTheReplayer(t *testing.T) {
	t.Parallel()
	for i, conflict := range lockConflicts {
		t.Run(conflict.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := t.Context()
			seq := uint64(i + 1)
			id := "delivery-parked-" + conflict.code
			raw := deliveryRaw(t, fakeKind, applyEpoch, seq, id, `{}`)
			raw.ParkLockConflict = true
			registry := NewRegistry(failingFirst("ci_fake_parked_conflict", &handlerCalls{}, raising(conflict.code)))
			batchRegistry := NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_batch_conflict", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
					return Applied{}, raising(conflict.code)(ctx, tx)
				}})
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, batchErr := ApplyBatch(ctx, tx, batchRegistry, []Raw{raw})
			_ = tx.Rollback(ctx)
			if !store.ReadSQLState(batchErr).Is(conflict.code) {
				t.Errorf("the batch that %s ended with ParkLockConflict set = %v; want SQLSTATE %s returned", conflict.name, batchErr, conflict.code)
			}
			result, err := applyAlone(t, pool, registry, raw)
			if err != nil || result.Parked != ParkedLockConflict {
				t.Fatalf("the apply alone that %s ended on the parking delivery = %+v, %v; want it parked %s and committed",
					conflict.name, result, err, ParkedLockConflict)
			}
			row, ok := readParked(t, pool, applyEpoch, seq)
			if !ok || row.reason != ParkedLockConflict || row.delivery != id {
				t.Fatalf("the parked row = %+v (held %t), want reason %s for %s", row, ok, ParkedLockConflict, id)
			}
			if n := claimsOf(t, pool, id); n != 0 {
				t.Errorf("the parked message holds %d claims, want 0: its savepoint rolled back", n)
			}
			outcome, err := NewReplayer(registry, nil).Batch(ctx, pool, time.Now())
			if err != nil || outcome.Applied[fakeKind] != 1 {
				t.Fatalf("the replay of the lock_conflict row = %+v, %v; want it applied once", outcome, err)
			}
			if _, ok := readParked(t, pool, applyEpoch, seq); ok {
				t.Errorf("the lock_conflict row is still parked after the replay applied it")
			}
			if n := claimsOf(t, pool, id); n != 1 {
				t.Errorf("the replayed message holds %d claims, want 1", n)
			}
		})
	}
}
