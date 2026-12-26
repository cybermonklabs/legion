package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// plantedSourceCost is the time a test plants for each source a seed batch reads (oneSourceSeeder.held),
// so the sizes and held times it checks are set by what the batches read and by no machine's speed.
const plantedSourceCost = time.Millisecond

// codeComments is how many comments writing a key in a code span the bound tests store: enough that
// a batch of all of them holds past oneSourceSeedBatchTarget at plantedSourceCost.
const codeComments = 600

// storeCodeComments writes codeComments comments that each write a key in a code span, which the
// one source seed owes, and puts the seed's cursor back at its start.
func storeCodeComments(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Run `+"`CORE-1`"+` ' || n || '.', $2
		from generate_series(1, $1::int) n
	`, codeComments, refsGrammarWritten); err != nil {
		t.Fatalf("write %d comments holding code: %v", codeComments, err)
	}
	if _, err := database.Pool.Exec(ctx, storedBeforeTheRelease); err != nil {
		t.Fatalf("put the seed's cursor back at the start: %v", err)
	}
}

// plantedSeeder is a seeder whose batches hold plantedSourceCost for each source they read, and
// which records what each held in helds.
func plantedSeeder(helds *[]time.Duration) *oneSourceSeeder {
	seeder := newOneSourceSeeder()
	seeder.held = func(batch refs.OneSourceSeedBatch) time.Duration {
		held := time.Duration(batch.Read) * plantedSourceCost
		*helds = append(*helds, held)
		return held
	}
	return seeder
}

// overBound is the first of helds past bound, as text, or "" where none is.
func overBound(helds []time.Duration, bound time.Duration) string {
	for index, held := range helds {
		if held > bound {
			return fmt.Sprintf("batch %d of %d held %v, past %v", index, len(helds), held, bound)
		}
	}
	return ""
}

// sumHeld is the total of helds.
func sumHeld(helds []time.Duration) time.Duration {
	var total time.Duration
	for _, held := range helds {
		total += held
	}
	return total
}

// Each batch of the one source seed holds no longer than its target (oneSourceSeedBatchTarget),
// whatever the size of the kind it reads: the seed sizes each batch by the time the one before it
// held (store.NextTimedBatch), doubling from one source while a batch holds under half the target.
// The control is the planted unbatched seed, one batch of each whole kind: on the same corpus its
// comment batch holds codeComments times the planted cost, past the bound, so the bound can fail.
// Both owe every comment.
func TestEachSeedBatchHoldsUnderItsBoundAndAnUnbatchedSeedDoesNot(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	storeCodeComments(t, database)

	var helds []time.Duration
	seeder := plantedSeeder(&helds)
	if _, err := service.seedOneSource(ctx, seeder, 0); err != nil || !seeder.done {
		t.Fatalf("run the seed to its end: done %t, %v", seeder.done, err)
	}
	if over := overBound(helds, oneSourceSeedBatchTarget); over != "" {
		t.Fatalf("the batched seed's %s", over)
	}
	if owed := owedRowsOf(t, database, refs.RefsOneSourceSeedOwed.Table()); len(owed) < codeComments {
		t.Fatalf("the batched seed owes %d sources, want at least the %d comments holding code", len(owed), codeComments)
	}
	if len(helds) < codeComments/int(oneSourceSeedBatchTarget/plantedSourceCost) {
		t.Fatalf("the batched seed ran %d batches, too few to have kept each under %v", len(helds), oneSourceSeedBatchTarget)
	}

	if _, err := database.Pool.Exec(ctx, `delete from refs_one_source_seed_owed`); err != nil {
		t.Fatalf("empty the bootstrap queue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, storedBeforeTheRelease); err != nil {
		t.Fatalf("put the seed's cursor back at the start: %v", err)
	}
	var unbatched []time.Duration
	for range 10 {
		batch, err := refs.SeedOneSourceBatch(ctx, database.Pool, 1_000_000, testOrigins, clock.Real())
		if err != nil {
			t.Fatalf("run the planted unbatched seed: %v", err)
		}
		unbatched = append(unbatched, time.Duration(batch.Read)*plantedSourceCost)
		if batch.Done {
			break
		}
	}
	if over := overBound(unbatched, oneSourceSeedBatchTarget); over == "" {
		t.Fatalf("the planted unbatched seed's batches held %v, none past %v: the bound cannot fail", unbatched, oneSourceSeedBatchTarget)
	}
	if owed := owedRowsOf(t, database, refs.RefsOneSourceSeedOwed.Table()); len(owed) < codeComments {
		t.Fatalf("the planted unbatched seed owes %d sources, want at least %d", len(owed), codeComments)
	}
}

// One pass of the one-source work seeds within its remaining budget and the batch that crosses
// it. The control runs the seed with no budget (seedOneSource with zero), and it seeds to the end.
func TestAOneSourcePassSeedsWithinItsBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		budget bool
	}{
		{"with the budget", true},
		{"control without the budget", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			storeCodeComments(t, database)
			work := newFormsDuty().one
			var helds []time.Duration
			work.seeder.held = plantedSeeder(&helds).held
			var more bool
			if row.budget {
				more = service.oneSourcePass(ctx, work, oneSourceTickBudget, steppingClock(0))
			} else if _, err := service.seedOneSource(ctx, work.seeder, 0); err != nil {
				t.Fatal(err)
			}
			spent := sumHeld(helds)
			if row.budget {
				if !more || work.seeder.done || spent < oneSourceTickBudget || spent > oneSourceTickBudget+oneSourceSeedBatchTarget {
					t.Fatalf("seed spent %v, done %t, more %t", spent, work.seeder.done, more)
				}
				return
			}
			if !work.seeder.done || spent <= oneSourceTickBudget {
				t.Fatalf("without budget seed spent %v, done %t", spent, work.seeder.done)
			}
		})
	}
}

// steppingClock is a clock whose every Now is step later than the one before it.
func steppingClock(step time.Duration) clock.Clock {
	at := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	return clocktest.WithNow(clock.Real(), func() time.Time {
		at = at.Add(step)
		return at
	})
}

// oweLiveComments writes count comments holding code and owes each to the live one source queue.
func oweLiveComments(t *testing.T, database *store.Store, count int) {
	t.Helper()
	for range count {
		comment := createRawComment(t, database, "Run `CORE-1` first.")
		if _, err := database.Pool.Exec(context.Background(), `insert into refs_one_source_owed (kind, id) values ('comment', $1::uuid)`, comment); err != nil {
			t.Fatalf("owe the comment: %v", err)
		}
	}
}

// One pass of the live one source queue ends once its rows have run for its budget, after the row
// that crossed it: on a clock that steps 100ms a reading and a budget of 500ms, the pass indexes
// five of twelve owed comments, reports more waiting, and leaves the rest owed for the next pass.
// The control removes the budget, and the pass indexes all twelve, as the batch limit alone allows.
// The one-source step shares oneSourceTickBudget; the other queues retain their batch bounds.
func TestAOneSourcePassEndsAtItsTimeBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		budget        time.Duration
		indexed, left int
		more          bool
	}{
		{"with the budget", 500 * time.Millisecond, 5, 7, true},
		{"control without the budget", 0, 12, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			oweLiveComments(t, database, 12)
			drain := newFormsDrain(refs.RefsOneSourceOwed)
			more, _ := service.formsDrainPass(ctx, drain, row.budget, steppingClock(100*time.Millisecond))

			if left := len(owedRowsOf(t, database, refs.RefsOneSourceOwed.Table())); more != row.more || drain.logged.Texts != row.indexed || left != row.left {
				t.Fatalf("the pass indexed %d texts, left %d owed and reports more waiting %t, want %d, %d and %t",
					drain.logged.Texts, left, more, row.indexed, row.left, row.more)
			}
		})
	}
}

// One tick's one source work, the live queue's drain, the seed and the bootstrap queue's drain
// together, stays within one oneSourceTickBudget and the row that crosses it: with twelve comments
// owed live, on a clock that steps 100ms a reading, the live drain indexes five rows and spends
// the budget, so the seed, which would hold 1ms a source, runs no batch and reports more waiting.
// The next tick is armed after this one returns, so the cycle includes blockIndexStep.
//
// The control gives the bootstrap queue a budget of its own, as the build before this one did:
// the same tick then seeds for another budget's worth too, so the tick's one source work passes
// one budget and one batch, and the bound can fail.
func TestOneSourceWorkSharesOneBudgetATick(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		separate bool
	}{
		{"one share a tick", false},
		{"control with a budget for each queue", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			storeCodeComments(t, database)
			oweLiveComments(t, database, 12)
			work := newFormsDuty().one
			clk := steppingClock(100 * time.Millisecond)
			var helds []time.Duration
			work.seeder.held = plantedSeeder(&helds).held
			if row.separate {
				_, liveSpent := service.formsDrainPass(ctx, work.live, oneSourceTickBudget, clk)
				seeded, err := service.seedOneSource(ctx, work.seeder, oneSourceTickBudget)
				if err != nil {
					t.Fatal(err)
				}
				if len(helds) == 0 || liveSpent+seeded <= oneSourceTickBudget+oneSourceSeedBatchTarget {
					t.Fatalf("separate budgets spent %v in %d seed batches", liveSpent+seeded, len(helds))
				}
				return
			}
			if !service.oneSourcePass(ctx, work, oneSourceTickBudget, clk) {
				t.Fatal("one-source work did not report pending work")
			}
			if len(helds) != 0 || work.live.logged.Texts != 5 {
				t.Fatalf("live indexed %d, seed ran %d batches", work.live.logged.Texts, len(helds))
			}
		})
	}
}

// The seed spends only what the live drain left of the tick's budget. Three live rows on a clock
// that steps 100ms a reading spend 300ms (the pass's start, two budget checks between rows and its
// end), so the seed, at a planted 1ms a source, has 200ms and the one batch that crosses it: it
// holds at most oneSourceTickBudget - 300ms + oneSourceSeedBatchTarget.
//
// The control gives the seed the whole budget after the same live drain, as a pass that passed
// `budget` rather than what is left would: the seed then holds past that bound, so it can fail.
func TestTheSeedGetsWhatTheLiveDrainLeftOfTheBudget(t *testing.T) {
	t.Parallel()
	const liveSpent = 300 * time.Millisecond
	bound := oneSourceTickBudget - liveSpent + oneSourceSeedBatchTarget
	for _, row := range []struct {
		name      string
		wholeSeed bool
	}{
		{"the seed takes what is left", false},
		{"control with a whole budget for the seed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			storeCodeComments(t, database)
			oweLiveComments(t, database, 3)
			work := newFormsDuty().one
			clk := steppingClock(100 * time.Millisecond)
			var helds []time.Duration
			work.seeder.held = plantedSeeder(&helds).held
			if row.wholeSeed {
				_, spent := service.formsDrainPass(ctx, work.live, oneSourceTickBudget, clk)
				if spent != liveSpent {
					t.Fatalf("the live drain of three rows spent %v, want %v", spent, liveSpent)
				}
				if _, err := service.seedOneSource(ctx, work.seeder, oneSourceTickBudget); err != nil {
					t.Fatal(err)
				}
				if seeded := sumHeld(helds); seeded <= bound {
					t.Fatalf("with a whole budget the seed held %v, want past %v: the bound cannot fail", seeded, bound)
				}
				return
			}
			if !service.oneSourcePass(ctx, work, oneSourceTickBudget, clk) {
				t.Fatal("the one source pass reports nothing waiting, want the unfinished seed")
			}
			if work.live.logged.Texts != 3 || len(helds) == 0 {
				t.Fatalf("the live drain indexed %d texts and the seed ran %d batches, want 3 and at least one", work.live.logged.Texts, len(helds))
			}
			if seeded := sumHeld(helds); seeded > bound {
				t.Fatalf("the seed held %v in %d batches after the live drain spent %v, want at most %v", seeded, len(helds), liveSpent, bound)
			}
		})
	}
}

// A pass whose context ends during the seed stops quietly, as one that ends during a drain does:
// a shutdown is no failure, so it logs no error. The control fails the seed for a cause of its own
// (its cursor table gone), and that failure is logged as an error, so the check can see one.
func TestASeedStoppedByItsContextLogsNoError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cancel bool
	}{
		{"the context ends during the seed", true},
		{"control with a seed that fails", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			blockIndexServiceOn(t, database)
			var logs logtest.Buffer
			service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour,
				Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
			storeCodeComments(t, database)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			work := newFormsDuty().one
			work.seeder.held = func(refs.OneSourceSeedBatch) time.Duration {
				cancel()
				return time.Millisecond
			}
			if !row.cancel {
				if _, err := database.Pool.Exec(context.Background(), `drop table refs_one_source_seed_cursor`); err != nil {
					t.Fatal(err)
				}
			}
			service.oneSourcePass(ctx, work, oneSourceTickBudget, steppingClock(0))
			logged := logs.Lines("dispatch: refs forms seed")
			if row.cancel && logged != "" {
				t.Fatalf("a seed its context stopped logged %q, want no line", logged)
			}
			if !row.cancel && !strings.Contains(logged, `"level":"ERROR"`) {
				t.Fatalf("a seed that failed logged %q, want an error line", logged)
			}
		})
	}
}

func TestTheSeedRetriesATimedOutBatchWithOneSource(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	storeCodeComments(t, database)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update refs_one_source_seed_cursor set done_at = now() where kind <> 'comment';
		create function refuse_large_one_source_batch() returns trigger language plpgsql as $$
		begin
			if (select count(*) from added) > 1 then
				raise exception 'planted statement timeout on a seed batch' using errcode = '57014';
			end if;
			return null;
		end $$;
		create trigger refuse_large_one_source_batch after insert on refs_one_source_seed_owed
			referencing new table as added for each statement execute function refuse_large_one_source_batch();
	`); err != nil {
		t.Fatal(err)
	}
	seeder := newOneSourceSeeder()
	seeder.size = 8
	seeder.held = func(refs.OneSourceSeedBatch) time.Duration { return time.Millisecond }
	if _, err := service.seedOneSource(ctx, seeder, time.Millisecond); err == nil || !strings.Contains(err.Error(), "57014") {
		t.Fatalf("the oversized batch returned %v, want the planted statement timeout", err)
	}
	if _, err := service.seedOneSource(ctx, seeder, time.Millisecond); err != nil {
		t.Fatalf("the next pass must make progress with one source: %v", err)
	}
	if seeder.seeded != 1 || seeder.done {
		t.Fatalf("the retry seeded %d sources, done %t, want one source and more work", seeder.seeded, seeder.done)
	}
}

func storeCatchUpAsks(t *testing.T, database *store.Store, count int) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, options, created_at)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Which ' || n || '?',
		       jsonb_build_array(jsonb_build_object('label', $2::text)), $3
		from generate_series(1, $1::int) n
	`, count, `[^a\"b]:     CORE-1`, refsGrammarWritten); err != nil {
		t.Fatalf("write %d catch-up asks: %v", count, err)
	}
	if _, err := database.Pool.Exec(ctx, `update refs_one_source_seed_cursor set done_at = now()`); err != nil {
		t.Fatalf("record the preceding seed as finished: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update refs_one_source_ask_catchup_cursor set after_id = null, done_at = null`); err != nil {
		t.Fatalf("put the ask catch-up cursor back at its start: %v", err)
	}
}

func TestOneSourceWorkSharesOneBudgetWithAskCatchUpWhenBootstrapIsDone(t *testing.T) {
	t.Parallel()
	t.Run("live drain spends the whole tick budget before catch-up", func(t *testing.T) {
		t.Parallel()
		database, service := blockIndexService(t)
		ctx := context.Background()
		storeCatchUpAsks(t, database, codeComments)
		oweLiveComments(t, database, 12)
		work := newFormsDuty().one
		work.seeder.done = true
		work.bootstrap.done = true
		var helds []time.Duration
		work.askCatchUp.held = plantedSeeder(&helds).held
		if !service.oneSourcePass(ctx, work, oneSourceTickBudget, steppingClock(100*time.Millisecond)) {
			t.Fatal("one-source pass did not report pending work")
		}
		if work.live.logged.Texts != 5 || len(helds) != 0 {
			t.Fatalf("live indexed %d and ask catch-up ran %d batches, want 5 and 0", work.live.logged.Texts, len(helds))
		}
	})

	t.Run("catch-up takes only what the live drain left", func(t *testing.T) {
		t.Parallel()
		const liveSpent = 300 * time.Millisecond
		bound := oneSourceTickBudget - liveSpent + oneSourceSeedBatchTarget
		database, service := blockIndexService(t)
		ctx := context.Background()
		storeCatchUpAsks(t, database, codeComments)
		oweLiveComments(t, database, 3)
		work := newFormsDuty().one
		work.seeder.done = true
		work.bootstrap.done = true
		var helds []time.Duration
		work.askCatchUp.held = plantedSeeder(&helds).held
		if !service.oneSourcePass(ctx, work, oneSourceTickBudget, steppingClock(100*time.Millisecond)) {
			t.Fatal("one-source pass reported nothing waiting while catch-up remained open")
		}
		if work.live.logged.Texts != 3 || len(helds) == 0 {
			t.Fatalf("live indexed %d and catch-up ran %d batches, want 3 and at least one", work.live.logged.Texts, len(helds))
		}
		if spent := sumHeld(helds); spent > bound {
			t.Fatalf("catch-up held %v in %d batches after %v live drain, want at most %v", spent, len(helds), liveSpent, bound)
		}
	})

	t.Run("cancelled catch-up logs no error and failing catch-up logs an error", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			cancel bool
		}{
			{"cancelled", true},
			{"control with failing catch-up", false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				blockIndexServiceOn(t, database)
				var logs logtest.Buffer
				service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour,
					Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
				testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
				storeCatchUpAsks(t, database, 4)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				work := newFormsDuty().one
				work.seeder.done = true
				work.bootstrap.done = true
				work.askCatchUp.held = func(refs.OneSourceSeedBatch) time.Duration {
					cancel()
					return time.Millisecond
				}
				if !row.cancel {
					if _, err := database.Pool.Exec(context.Background(), `drop table refs_one_source_ask_catchup_cursor`); err != nil {
						t.Fatal(err)
					}
				}
				service.oneSourcePass(ctx, work, oneSourceTickBudget, steppingClock(0))
				logged := logs.Lines("dispatch: refs forms seed")
				if row.cancel && logged != "" {
					t.Fatalf("cancelled catch-up logged %q, want no line", logged)
				}
				if !row.cancel && !strings.Contains(logged, `"level":"ERROR"`) {
					t.Fatalf("failed catch-up logged %q, want an error line", logged)
				}
			})
		}
	})

	t.Run("timed-out catch-up batch rolls back and retries with one ask", func(t *testing.T) {
		t.Parallel()
		database, service := blockIndexService(t)
		storeCatchUpAsks(t, database, 8)
		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, `
			create function refuse_large_one_source_catchup_batch() returns trigger language plpgsql as $$
			begin
				if (select count(*) from added) > 1 then
					raise exception 'planted statement timeout on a catch-up batch' using errcode = '57014';
				end if;
				return null;
			end $$;
			create trigger refuse_large_one_source_catchup_batch after insert on refs_one_source_owed
				referencing new table as added for each statement execute function refuse_large_one_source_catchup_batch();
		`); err != nil {
			t.Fatal(err)
		}
		catchUp := newOneSourceAskCatchUp()
		catchUp.size = 8
		catchUp.held = func(refs.OneSourceSeedBatch) time.Duration { return time.Millisecond }
		if _, err := service.seedOneSource(ctx, catchUp, time.Millisecond); err == nil || !strings.Contains(err.Error(), "57014") {
			t.Fatalf("oversized catch-up batch returned %v, want planted 57014", err)
		}
		var afterFail *string
		if err := database.Pool.QueryRow(ctx, `select after_id::text from refs_one_source_ask_catchup_cursor`).Scan(&afterFail); err != nil {
			t.Fatalf("read catch-up cursor after timeout: %v", err)
		}
		if afterFail != nil || catchUp.size != 1 {
			t.Fatalf("after timeout after_id=%v size=%d, want nil and 1", afterFail, catchUp.size)
		}
		if _, err := service.seedOneSource(ctx, catchUp, time.Millisecond); err != nil {
			t.Fatalf("retry with one ask failed: %v", err)
		}
		if catchUp.seeded != 1 || catchUp.done {
			t.Fatalf("retry owed %d asks, done=%t, want 1 and false", catchUp.seeded, catchUp.done)
		}
	})
}
