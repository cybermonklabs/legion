//go:build testhooks

package store

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crowdedRows = 100

func openCrowdedBlock(t *testing.T) (*Store, keyFill) {
	t.Helper()
	database := openTestStore(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `create table crowded_block (id int primary key, fills int not null default 0, padding text);
		alter table crowded_block alter column padding set storage plain;
		grant select on crowded_block to dispatch_reader;
		create function fill_crowded_block(first tid, past tid) returns bigint language plpgsql as $$
		declare changed bigint;
		begin
			if (select count(*) from crowded_block where id <= 100 and fills = 0 and ctid >= first and ctid < past) > 16 then
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			with written as (
				update crowded_block set fills = fills + 1
				where ctid >= first and ctid < past and fills = 0 returning 1
			) select count(*) into changed from written;
			return changed;
		end $$`)
	changeRow(t, database, `insert into crowded_block (id) select n from generate_series(1, $1::int) n`, crowdedRows)
	var blocks int
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct split_part(ctid::text, ',', 1)) from crowded_block`).Scan(&blocks); err != nil || blocks != 1 {
		t.Fatalf("the crowded rows fill %d blocks (%v), want 1", blocks, err)
	}
	return database, keyFill{table: "crowded_block", statement: `select filled, filled, 0 from fill_crowded_block($1::tid, $2::tid) filled`}
}

func crowdedBlockWalk(t *testing.T, database *Store, fill keyFill) blockWalk {
	t.Helper()
	changeRow(t, database, `insert into key_fills(table_name) values ('crowded_block')`)
	var place blockPlace
	return blockWalk{
		over:      "crowded_block",
		load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		committed: func(reached blockPlace) { place = reached },
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&stale, new(int64), new(int64))
			return stale, err
		},
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			_, err := tx.Exec(ctx, `update key_fills set next_block = $1, stale = $2, done_at = case when $3 then now() end where table_name = 'crowded_block'`,
				reached.next, reached.stale, reached.done)
			return err
		},
	}
}

func requireCrowdedBlockFilledOnce(t *testing.T, database *Store, rows int) {
	t.Helper()
	var once, total int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where fills = 1), count(*) from crowded_block`).Scan(&once, &total); err != nil || once != rows || total != rows {
		t.Errorf("the fill wrote %d of %d rows once (%v), want each of %d", once, total, err, rows)
	}
	if record := readKeyFill(t, database, "crowded_block"); !record.done {
		t.Errorf("the fill's record is %+v, want done", record)
	}
}

func TestAKeyFillTakesABlockThatDoesNotFitInParts(t *testing.T) {
	database, fill := openCrowdedBlock(t)
	if err := database.fillTable(testwait.Context(t), discardLog, nil, fill); err != nil {
		t.Fatalf("fill a block that fits only in parts: %v", err)
	}
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
	if record := readKeyFill(t, database, "crowded_block"); record.filled != crowdedRows {
		t.Errorf("the fill's record is %+v, want %d filled rows", record, crowdedRows)
	}
	var counted bool
	if err := database.Pool.QueryRow(t.Context(), `select unsourced is not null from key_fills where table_name = 'crowded_block'`).Scan(&counted); err != nil || counted {
		t.Errorf("the fill of a table that is given no count stores one: %t (%v), want null", counted, err)
	}
}

func TestAKeyFillStoppedInABlockTakesThatBlockAgain(t *testing.T) {
	database, fill := openCrowdedBlock(t)
	resume := stopAtTheSecondCrowdedSave(t, database, fill)
	var written, stale int64
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from crowded_block where fills = 1), stale
		from key_fills where table_name = 'crowded_block'`).Scan(&written, &stale); err != nil {
		t.Fatal(err)
	}
	record := readKeyFill(t, database, "crowded_block")
	if written == 0 || written == crowdedRows || record.next != 0 || stale != written || record.filled != written || record.done {
		t.Fatalf("the stopped fill left %d filled rows, stale=%d and record=%+v; want the first part counted without advancing block 0", written, stale, record)
	}
	resume(discardLog)
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
	if record := readKeyFill(t, database, "crowded_block"); record.filled != crowdedRows {
		t.Errorf("the resumed fill's record is %+v, want %d filled rows", record, crowdedRows)
	}
}

// TestAKeyFillCountsARowWithoutItsSourceOnce stops a fill inside a block and lets it take that block again.
func TestAKeyFillCountsARowWithoutItsSourceOnce(t *testing.T) {
	for _, walk := range []struct{ name, statement string }{
		{"a fill that needs a second walk", `select filled, filled, 0 from fill_crowded_block($1::tid, $2::tid) filled`},
		{"one walk over rows that are filled", `select passed, passed, 0 from pass_crowded_block($1::tid, $2::tid) passed`},
	} {
		t.Run(walk.name, func(t *testing.T) {
			database, fill := openCrowdedBlock(t)
			changeRow(t, database, `create function pass_crowded_block(first tid, past tid) returns bigint language plpgsql as $$
				begin
					if (select count(*) from crowded_block where ctid >= first and ctid < past) > 16 then
						raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
					end if;
					return 0;
				end $$`)
			fill.statement, fill.unsourced = walk.statement, "t.id % 10 = 0"
			unsourced := func() (counted string) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(unsourced::text, 'none') from key_fills where table_name = 'crowded_block'`).Scan(&counted); err != nil {
					t.Fatal(err)
				}
				return counted
			}
			resume := stopAtTheSecondCrowdedSave(t, database, fill)
			if counted := unsourced(); counted != "0" {
				t.Fatalf("the fill stopped inside its first block with a count of %s, want 0", counted)
			}
			var logged bytes.Buffer
			resume(slog.New(slog.NewTextHandler(&logged, nil)))
			if counted := unsourced(); counted != "10" {
				t.Errorf("the ended fill counts %s rows without their source, want 10", counted)
			}
			if want := `msg="dispatch: the key fill leaves rows without their source" table=crowded_block rows=10`; strings.Count(logged.String(), want) != 1 {
				t.Errorf("the fill does not log %s once:\n%s", want, logged.String())
			}
		})
	}
}

func stopAtTheSecondCrowdedSave(t *testing.T, database *Store, fill keyFill) (resume func(*slog.Logger)) {
	t.Helper()
	changeRow(t, database, `create sequence crowded_save_attempt;
		create function stop_second_crowded_save() returns trigger language plpgsql as $$
		begin
			if new.table_name = 'crowded_block' and nextval('crowded_save_attempt') = 2 then
				raise exception 'stop after the first committed part';
			end if;
			return new;
		end $$;
		create trigger stop_second_crowded_save before update on key_fills for each row execute function stop_second_crowded_save()`)
	if err := database.fillTable(testwait.Context(t), discardLog, nil, fill); !ReadSQLState(err).Is(pgerrcode.RaiseException) {
		t.Fatalf("the stopped fill answered %v, want the second save refused", err)
	}
	return func(log *slog.Logger) {
		t.Helper()
		changeRow(t, database, `drop trigger stop_second_crowded_save on key_fills`)
		if err := database.fillTable(testwait.Context(t), log, nil, fill); err != nil {
			t.Fatalf("resume the fill: %v", err)
		}
	}
}

func TestAKeyFillKeepsItsPartialPlaceWhenCommitFails(t *testing.T) {
	database, fill := openCrowdedBlock(t)
	walk := crowdedBlockWalk(t, database, fill)
	changeRow(t, database, `create sequence crowded_commit_attempt;
		create function refuse_second_crowded_commit() returns trigger language plpgsql as $$
		begin
			if new.table_name = 'crowded_block' and nextval('crowded_commit_attempt') = 2 then
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_second_crowded_commit after update on key_fills
			deferrable initially deferred for each row execute function refuse_second_crowded_commit()`)
	run := walk.run
	var starts []string
	var firstRetry int
	commits := 0
	walk.run = func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		starts = append(starts, first)
		return run(ctx, tx, first, past)
	}
	committed := walk.committed
	walk.committed = func(reached blockPlace) {
		committed(reached)
		commits++
		if commits == 1 {
			firstRetry = len(starts)
		}
	}
	if err := database.walkBlocks(testwait.Context(t), walk); err != nil {
		t.Fatalf("retry a refused partial commit: %v", err)
	}
	if firstRetry == 0 || len(starts) <= firstRetry+1 || starts[firstRetry] != starts[firstRetry+1] || starts[firstRetry] == "(0,0)" || starts[firstRetry] == "(0,1)" {
		t.Errorf("batch starts=%v, first partial retry at %d; want the failed part retried from its committed row, not skipped or restarted", starts, firstRetry)
	}
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
}

func TestAKeyFillInABlockFollowsARowThatLeavesIt(t *testing.T) {
	database, fill := openCrowdedBlock(t)
	walk := crowdedBlockWalk(t, database, fill)
	run := walk.run
	moved := false
	walk.run = func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		if !moved && first == "(0,17)" {
			moved = true
			changeRow(t, database, `update crowded_block set padding = repeat('p', 7000) where id = 17 and fills = 0`)
			var left bool
			if err := database.Pool.QueryRow(t.Context(), `select ctid >= '(1,0)'::tid and fills = 0 from crowded_block where id = 17`).Scan(&left); err != nil || !left {
				t.Fatalf("the row left block 0 unfilled=%t (%v), want true", left, err)
			}
		}
		return run(ctx, tx, first, past)
	}
	if err := database.walkBlocks(testwait.Context(t), walk); err != nil {
		t.Fatalf("fill beside a row that moves: %v", err)
	}
	if !moved {
		t.Fatal("the fill never reached its second partial range")
	}
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
}

func TestAKeyFillGrowsAgainAfterAHardBlock(t *testing.T) {
	database, fill := openCrowdedBlock(t)
	changeRow(t, database, `insert into crowded_block (id, padding) select n, repeat('p', 1000) from generate_series(101, 1100) n`)
	walk := crowdedBlockWalk(t, database, fill)
	run := walk.run
	var grown bool
	walk.run = func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		var firstBlock, firstRow, pastBlock, pastRow int64
		if _, err := fmt.Sscanf(first, "(%d,%d)", &firstBlock, &firstRow); err != nil {
			return 0, err
		}
		if _, err := fmt.Sscanf(past, "(%d,%d)", &pastBlock, &pastRow); err != nil {
			return 0, err
		}
		if firstBlock > 0 && firstRow == 0 && pastRow == 0 && pastBlock-firstBlock == 64 {
			grown = true
		}
		return run(ctx, tx, first, past)
	}
	if err := database.walkBlocks(testwait.Context(t), walk); err != nil {
		t.Fatalf("fill cheap pages after a hard block: %v", err)
	}
	if !grown {
		t.Error("the fill never returned to a 64-block batch after leaving its hard block")
	}
	requireCrowdedBlockFilledOnce(t, database, 1100)
}

// TestAKeyFillKeepsAStepThatItsLimitHasNoRoomToDouble: a batch of the walk has one second, half of the
// deadlock_timeout of 2 s that the walk sets, and each block of the table holds one row, which takes
// 0.23 of it. So each step of four blocks or more runs out of time, and a step of two full blocks
// commits after more than a third of its limit and is not doubled. The first try of two full blocks
// after such a commit takes as long as four blocks, as a try on a busy machine can, and the walk halves
// it. The committed batches cover each block of the table once, in order. The test counts no batches:
// how many tries run out on a busy machine is not what it tests.
func TestAKeyFillKeepsAStepThatItsLimitHasNoRoomToDouble(t *testing.T) {
	database := openTestStore(t)
	deadlock := 2 * time.Second
	limit := deadlock / 2
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `create table steady_blocks (id int, padding text);
		alter table steady_blocks alter column padding set storage plain;
		insert into steady_blocks select n, repeat('p', 5000) from generate_series(1, 12) n`)
	var tableBlocks int64
	if err := database.Pool.QueryRow(t.Context(), `select pg_relation_size('steady_blocks') / current_setting('block_size')::bigint`).Scan(&tableBlocks); err != nil {
		t.Fatal(err)
	}
	type span struct{ first, past [2]int64 }
	blocks := func(s span) int64 {
		if s.first[1] != 0 || s.past[1] != 0 {
			return 0
		}
		return s.past[0] - s.first[0]
	}
	full := func(s span) bool { return blocks(s) == 2 && s.past[0] <= tableBlocks }
	var place blockPlace
	var spans []span
	var kept []bool
	slow, twoKept := -1, false
	err := database.walkBlocks(testwait.Context(t), blockWalk{
		over:     "steady_blocks",
		settings: fmt.Sprintf(`; set local deadlock_timeout = %d`, deadlock.Milliseconds()),
		load:     func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		committed: func(reached blockPlace) {
			place, kept[len(kept)-1] = reached, true
			twoKept = twoKept || full(spans[len(spans)-1])
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
			var s span
			if _, err := fmt.Sscanf(first+past, "(%d,%d)(%d,%d)", &s.first[0], &s.first[1], &s.past[0], &s.past[1]); err != nil {
				return 0, err
			}
			share := 0.23
			if slow < 0 && twoKept && full(s) {
				slow, share = len(spans), 0.46
			}
			spans, kept = append(spans, s), append(kept, false)
			_, err := tx.Exec(ctx, `select pg_sleep($1::float8 * count(*)) from steady_blocks where ctid >= $2::tid and ctid < $3::tid`, limit.Seconds()*share, first, past)
			return 0, err
		},
	})
	if err != nil {
		t.Fatalf("walk blocks that each take the same time: %v", err)
	}
	covered := [2]int64{0, 1}
	for i, s := range spans {
		if blocks(s) > 2 && kept[i] {
			t.Fatalf("the walk committed %v of the batches %v, want each step of more than two blocks to run out of time", kept, spans)
		}
		if !kept[i] {
			continue
		}
		if from := [2]int64{s.first[0], max(s.first[1], 1)}; from != covered {
			t.Fatalf("the walk committed %v of the batches %v, want the committed batches to cover each block of the table once, in order: batch %d begins at %v, and the committed batches before it end at %v", kept, spans, i, from, covered)
		}
		covered = [2]int64{s.past[0], max(s.past[1], 1)}
	}
	if covered[0] < tableBlocks {
		t.Fatalf("the walk committed %v of the batches %v, want the committed batches to reach the end of the table's %d blocks, not %v", kept, spans, tableBlocks, covered)
	}
	if slow < 0 || kept[slow] || slow+1 >= len(spans) || blocks(spans[slow+1]) > 1 {
		t.Errorf("the walk committed %v of the batches %v, want the slow try at %d, the first of two full blocks after such a step committed, to run out and the next try to span at most one block", kept, spans, slow)
	}
	for i, s := range spans[:len(spans)-1] {
		if full(s) && kept[i] && blocks(spans[i+1]) > 2 {
			t.Errorf("the walk committed %v of the batches %v, want no committed step of two full blocks to double", kept, spans)
		}
	}
}

type tryLimits struct{ transaction, lock time.Duration }

func readTryLimits(t *testing.T, tx pgx.Tx) tryLimits {
	t.Helper()
	var transaction, lock int64
	if err := tx.QueryRow(t.Context(), `select (1000 * extract(epoch from current_setting('transaction_timeout')::interval))::bigint,
		(1000 * extract(epoch from current_setting('lock_timeout')::interval))::bigint`).Scan(&transaction, &lock); err != nil {
		t.Fatalf("read the limits of a try: %v", err)
	}
	return tryLimits{time.Duration(transaction) * time.Millisecond, time.Duration(lock) * time.Millisecond}
}

func TestARowThatRanOutOfTimeGetsItsTablesLongerLimitAndASaveThatWaitsForItSucceeds(t *testing.T) {
	t.Parallel()
	database, fill := openCrowdedBlock(t)
	deadlock := keyFillDeadlockTimeout(t, database)
	changeRow(t, database, fmt.Sprintf(`create function slow_crowded_row() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_crowded_row before update of fills on crowded_block for each row when (old.id = 40) execute function slow_crowded_row()`,
		deadlock.Seconds()*1.3))
	walk := crowdedBlockWalk(t, database, fill)
	walk.rowLimit = 2 * deadlock
	usual, long := tryLimits{deadlock / 2, deadlock / 4}, tryLimits{walk.rowLimit, deadlock / 4}
	run := walk.run
	limits := map[string][]tryLimits{}
	var saved chan error
	walk.run = func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		limit := readTryLimits(t, tx)
		limits[first] = append(limits[first], limit)
		if first == "(0,40)" && limit != usual && saved == nil {
			if _, err := tx.Exec(ctx, `select from crowded_block where id = 40 for no key update`); err != nil {
				return 0, err
			}
			saved = make(chan error, 1)
			go func() {
				_, err := database.Pool.Exec(t.Context(), `update crowded_block set padding = 'saved' where id = 40`)
				saved <- err
			}()
			testwait.Until(t, "the save to wait for the row that the fill holds", func() (waits, met bool) {
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
					BackendPID(tx)).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
		}
		return run(ctx, tx, first, past)
	}
	if err := database.walkBlocks(testwait.Context(t), walk); err != nil {
		t.Fatalf("fill a row that takes longer than the usual limit: %v", err)
	}
	if tries := limits["(0,40)"]; len(tries) < 2 || tries[0] != usual || tries[1] != long {
		t.Errorf("the slow row's tries had the limits %v, want %v and then %v", tries, usual, long)
	}
	if tries := limits["(0,41)"]; len(tries) == 0 || tries[0] != usual {
		t.Errorf("the tries of the row after it had the limits %v, want %v first", tries, usual)
	}
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
	if saved == nil {
		t.Fatal("no try of the slow row had a longer limit, so no save waited for one")
	}
	if err := testwait.Receive(t, "the save to succeed once the fill has committed the row", saved); err != nil {
		t.Errorf("the save that waited for the slow row: %v", err)
	}
	var padding string
	if err := database.Pool.QueryRow(t.Context(), `select padding from crowded_block where id = 40`).Scan(&padding); err != nil || padding != "saved" {
		t.Errorf("the slow row holds %q (%v), want what the save wrote", padding, err)
	}
}

func TestARowThatAnotherTransactionHoldsGetsNoLongerLimit(t *testing.T) {
	t.Parallel()
	const heldFor, deadlock = 3, time.Minute
	database, fill := openCrowdedBlock(t)
	usual := tryLimits{deadlock / 2, deadlock / 4}
	walk := crowdedBlockWalk(t, database, fill)
	walk.settings = fmt.Sprintf(`; set local deadlock_timeout = %d`, deadlock.Milliseconds())
	walk.rowLimit = 2 * deadlock
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `select from crowded_block where id = 40 for update`); err != nil {
		t.Fatal(err)
	}
	run := walk.run
	var tries []tryLimits
	walk.run = func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		limits := readTryLimits(t, tx)
		if _, err := tx.Exec(ctx, `set local lock_timeout = '50ms'`); err != nil {
			return 0, err
		}
		if first != "(0,40)" {
			return run(ctx, tx, first, past)
		}
		if tries = append(tries, limits); len(tries) > heldFor {
			if err := holder.Rollback(ctx); err != nil {
				return 0, err
			}
			return run(ctx, tx, first, past)
		}
		stale, err := run(ctx, tx, first, past)
		if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("try %d of the held row ended with %v, want its lock's limit", len(tries), err)
		}
		return stale, err
	}
	if err := database.walkBlocks(testwait.Context(t), walk); err != nil {
		t.Fatalf("fill a row that another transaction held: %v", err)
	}
	if want := slices.Repeat([]tryLimits{usual}, heldFor+1); !slices.Equal(tries, want) {
		t.Errorf("the held row's tries had the limits %v, want %v", tries, want)
	}
	requireCrowdedBlockFilledOnce(t, database, crowdedRows)
}

func TestTheKeyFillNamesARowThatOutlastsItsTablesLongerLimit(t *testing.T) {
	t.Parallel()
	database, fill := openCrowdedBlock(t)
	fill.rowLimit = 2 * keyFillDeadlockTimeout(t, database)
	changeRow(t, database, fmt.Sprintf(`create sequence long_tries;
		create function endless_crowded_row() returns trigger language plpgsql as $$
		begin
			if current_setting('transaction_timeout')::interval = make_interval(secs => %f) then
				perform nextval('long_tries');
			end if;
			raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
		end $$;
		create trigger endless_crowded_row after update on crowded_block for each row when (old.id = 40) execute function endless_crowded_row()`,
		fill.rowLimit.Seconds()))
	var logged bytes.Buffer
	err := database.fillKeys(testwait.Context(t), slog.New(slog.NewTextHandler(&logged, nil)), nil, []keyFill{fill})
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the fill answers %v, want the row's last cancellation", err)
	}
	for _, words := range []string{"one row of crowded_block, (0,40) ", `\"id\": 40`, "could not finish within " + fill.rowLimit.String(), "its last try ran", "left_out=[crowded_block]"} {
		if !strings.Contains(logged.String(), words) {
			t.Errorf("the log does not say %q: %s", words, logged.String())
		}
	}
	var long int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(pg_sequence_last_value('long_tries'), 0)`).Scan(&long); err != nil || long != keyFillRowTries-1 {
		t.Errorf("%d tries of the row had the longer limit (%v), want each of the %d but the first", long, err, keyFillRowTries)
	}
	if record := readKeyFill(t, database, "crowded_block"); record.done {
		t.Errorf("the fill's record is %+v, want a table that is not done", record)
	}
}
