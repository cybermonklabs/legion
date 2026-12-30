package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// KeyCount says how many rows of a table hold a wrong key, of four kinds, and how many hold no complete one. All five are
// to be 0. A row that an update moved during the count is counted as it was and as it is.
type KeyCount struct {
	Table string
	// Relations is how many relations the count opened: the table, or its partitions. At 0 it has read nothing.
	Relations int
	Rows      int64
	// Expected is how many rows PostgreSQL's statistics give the table, and below 0 where they give none.
	Expected int64
	// Unfinished counts the rows that the fill leaves without complete keys, because nothing says where they belong.
	Unfinished int64
	// Differs counts the rows into which the fill would write other keys, one that has none among them.
	Differs int64
	// Elsewhere counts the rows that their last writer placed, and in another project than the one that the writer names.
	Elsewhere int64
	// Unjudged counts the rows whose writer cannot be judged.
	Unjudged int64
	// Behind counts the rows that a step of KeyFillStepsToBeginAgain would change: a server of an older release wrote them
	// after the step had ended.
	Behind int64
	// Repeated says how often PostgreSQL cancelled a statement of the count, which was then sent again.
	Repeated int
	Took     time.Duration
}

// Wrong says whether the table holds a wrong key. An unfinished row holds none.
func (count KeyCount) Wrong() bool {
	return count.Differs != 0 || count.Elsewhere != 0 || count.Unjudged != 0 || count.Behind != 0
}

// KeyCountTables lists the tables whose rows store keys that KeyCounter can judge. A partition's rows are its partitioned table's.
func KeyCountTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.installed() || table.TargetOnly
	})
}

// KeyCounter counts the wrong keys of a table by ranges of blocks.
type KeyCounter struct {
	Clock clock.Clock
	Log   *slog.Logger
	// Blocks is how many blocks the first range has. A quick range doubles the next one, and a cancelled one halves it.
	Blocks int64
	// Statement bounds a range. A read replica may cancel a statement that runs for more than max_standby_streaming_delay,
	// 30 seconds by default, because it holds up the replay.
	Statement time.Duration
	// Duty is the share of its own time that the counter spends in ranges, above 0 and at most 1. It sleeps for the rest.
	Duty float64
}

// Unlikely says whether Rows is far from what PostgreSQL expects: its statistics are old, or the count has missed rows.
func (count KeyCount) Unlikely() bool {
	return count.Expected >= 1000 && (count.Rows < count.Expected/2 || count.Rows/2 > count.Expected)
}

// NewKeyCounter returns the counter for a database of production's size.
func NewKeyCounter(c clock.Clock, log *slog.Logger, duty float64) KeyCounter {
	return KeyCounter{Clock: c, Log: log, Blocks: 1024, Statement: 10 * time.Second, Duty: duty}
}

const (
	keyCountMostBlocks = int64(16384)
	keyCountTries      = 8
	keyCountMoment     = 5 * time.Minute

	// A transaction id is 32 bits wide and wraps around, so a row version is newer than $1 where it lies in the half after it.
	keyCountWrittenSince = `(t.xmin::text::bigint - $1::bigint + 4294967296) % 4294967296 < 2147483648`
	keyCountInRange      = `t.ctid >= $2::tid and t.ctid < $3::tid and not (` + keyCountWrittenSince + `)`
)

func keyCountSQL(name, relation, where string) (string, error) {
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
	if err != nil {
		return "", err
	}
	owed, err := keyCountOwed(name, metadata)
	if err != nil {
		return "", err
	}
	placement := metadata.Placement
	for _, part := range []string{metadata.Complete, metadata.ExpectedKeys, placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject} {
		if strings.TrimSpace(part) == "" {
			return "", fmt.Errorf("the keys of %s cannot be counted, because its metadata names no key or no rule for one", name)
		}
	}
	return fmt.Sprintf(`select count(*),
	count(*) filter (where not source.complete and not source.owed),
	count(*) filter (where source.owed),
	count(*) filter (where source.writer_decides and source.writer_known and source.writer_project is not null and source.row_project is distinct from source.writer_project),
	count(*) filter (where source.writer_decides is null or source.writer_decides and source.writer_known is not true)
from %s t
cross join lateral (select (%s) is true as complete, (%s) is true as owed, (%s)::boolean as writer_decides, (%s)::text as writer_project, (%s)::boolean as writer_known, (%s)::text as row_project offset 0) source
where %s`,
		relation, metadata.Complete, owed, placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject, where), nil
}

// keyCountOwed is the condition under which the fill would write other keys into row t. The tables whose keys their own
// columns state are compared with those.
func keyCountOwed(name string, metadata RowSecurityMetadata) (string, error) {
	if len(RowSecurityClasses[name].CustomKeyColumns) == 0 {
		return RowSecurityClasses.KeysOwedSQL(name)
	}
	stored := make([]string, len(metadata.Columns))
	expected := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + metadata.ExpectedKeys + ") k)", nil
}

type keyCountLeaf struct {
	Name         string
	Blocks, Rows int64
}

// Count counts the wrong keys of table over conn. It reads ranges of blocks, each in a statement of its own, so it holds no
// snapshot for long. An update can move a row out of a range that is still to come into one that has been read, so a last
// statement judges every row version written since the start, under one snapshot. Where both find nothing, no row was wrong
// at the moment of that snapshot.
//
// The keys that a row copied can lack a project without differing from what the fill would compare. The steps of
// KeyFillStepsToBeginAgain find such rows, so Count asks what they ask, over the ranges that they walk. A row that an
// update moves meanwhile can escape that question, as it can escape the step.
func (counter KeyCounter) Count(ctx context.Context, conn *pgx.Conn, table string) (KeyCount, error) {
	count := KeyCount{Table: table}
	began := counter.Clock.Now()
	if _, err := conn.Exec(ctx, `set jit = off; set plan_cache_mode = force_custom_plan`); err != nil {
		return count, fmt.Errorf("prepare the count of %s: %w", table, err)
	}
	var since int64
	if err := conn.QueryRow(ctx, `select mod(pg_snapshot_xmin(pg_current_snapshot())::text::numeric, 4294967296)::bigint`).Scan(&since); err != nil {
		return count, fmt.Errorf("read where the count of %s begins: %w", table, err)
	}
	leaves, err := count.leaves(ctx, conn, table)
	if err != nil {
		return count, err
	}
	for _, leaf := range leaves {
		count.Relations++
		if count.Expected += leaf.Rows; leaf.Rows < 0 {
			count.Expected = math.MinInt64 / 2
		}
		statement, err := keyCountSQL(table, leaf.Name, keyCountInRange)
		if err != nil {
			return count, err
		}
		if err := counter.walk(ctx, &count, leaf, func(first, past string) error {
			return count.add(ctx, conn, counter.Statement, statement, since, first, past)
		}); err != nil {
			return count, err
		}
	}
	statement, err := keyCountSQL(table, pgx.Identifier{"public", table}.Sanitize(), keyCountWrittenSince)
	if err != nil {
		return count, err
	}
	if err := count.retry(ctx, func() error { return count.add(ctx, conn, keyCountMoment, statement, since) }); err != nil {
		return count, fmt.Errorf("count the keys of the rows of %s that were written since its count began: %w", table, err)
	}
	for _, step := range rowSecurityKeyFills() {
		if step.table != table || step.picks == "" && step.places == "" {
			continue
		}
		leaves, err := count.leaves(ctx, conn, cmp.Or(step.over, step.table))
		if err != nil {
			return count, err
		}
		for _, leaf := range leaves {
			if err := counter.walk(ctx, &count, leaf, func(first, past string) error {
				if err := limitStatement(ctx, conn, counter.Statement); err != nil {
					return err
				}
				behind, err := step.leftBehind(ctx, conn, first, past)
				count.Behind += behind
				return err
			}); err != nil {
				return count, fmt.Errorf("ask what the step %s would change: %w", step.progress, err)
			}
		}
	}
	count.Took = counter.Clock.Now().Sub(began)
	return count, nil
}

func (count *KeyCount) leaves(ctx context.Context, conn *pgx.Conn, table string) ([]keyCountLeaf, error) {
	var leaves []keyCountLeaf
	if err := count.retry(ctx, func() error {
		// pg_partition_tree answers nothing for a table without partitions, which is read itself.
		rows, err := conn.Query(ctx, `select format('%I.%I', n.nspname, c.relname), pg_relation_size(c.oid) / current_setting('block_size')::bigint, c.reltuples::bigint
			from (select ('public.' || $1)::regclass as oid) named
			join pg_class c on c.oid = named.oid and c.relkind = 'r' or c.oid in (select part.relid from pg_partition_tree(named.oid) part where part.isleaf)
			join pg_namespace n on n.oid = c.relnamespace order by 1`, table)
		if err != nil {
			return err
		}
		leaves, err = pgx.CollectRows(rows, pgx.RowToStructByPos[keyCountLeaf])
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the size of %s: %w", table, err)
	}
	if len(leaves) == 0 {
		return nil, fmt.Errorf("%s has no relation that holds rows, so its keys cannot be counted", table)
	}
	return leaves, nil
}

// walk calls read for each range of the leaf's blocks, and again where that can succeed later.
func (counter KeyCounter) walk(ctx context.Context, count *KeyCount, leaf keyCountLeaf, read func(first, past string) error) error {
	var said time.Time
	blocks, tries := counter.Blocks, 0
	for next := int64(0); next < leaf.Blocks; {
		from := counter.Clock.Now()
		if said.IsZero() {
			said = from
		}
		if err := read(fmt.Sprintf("(%d,0)", next), fmt.Sprintf("(%d,0)", next+blocks)); err != nil {
			if tries++; !keyCountPasses(ctx, err) || tries == keyCountTries {
				return fmt.Errorf("count the keys of %s from block %d of %s: %w", count.Table, next, leaf.Name, err)
			}
			count.Repeated++
			blocks = max(blocks/2, 1)
			continue
		}
		next, tries = next+blocks, 0
		now := counter.Clock.Now()
		ran := now.Sub(from)
		if ran < counter.Statement/4 {
			blocks = min(blocks*2, max(keyCountMostBlocks, counter.Blocks))
		}
		if counter.Duty < 1 {
			if err := counter.Clock.Sleep(ctx, time.Duration(float64(ran)*(1/counter.Duty-1))); err != nil {
				return err
			}
		}
		if now.Sub(said) >= keyFillProgressEvery {
			said = now
			counter.Log.Info("dispatch: the count of the keys goes on", "table", count.Table, "relation", leaf.Name, "blocks", min(next, leaf.Blocks), "of", leaf.Blocks, "rows", count.Rows)
		}
	}
	return nil
}

// leftBehind counts the rows that the step would change in the blocks from first to past.
func (fill keyFill) leftBehind(ctx context.Context, q Queryer, first, past string) (rows int64, err error) {
	if fill.places == "" {
		err = q.QueryRow(ctx, fill.picks+` select count(*) from `+fill.picked, first, past).Scan(&rows)
		return rows, err
	}
	var sessions []string
	if err := q.QueryRow(ctx, fill.places, first, past).Scan(&sessions); err != nil {
		return 0, err
	}
	waiting := make([]sessionPlace, len(sessions))
	for index, session := range sessions {
		waiting[index].Session = session
	}
	for len(waiting) != 0 {
		found, _, unfinished, err := readSessionPlaces(ctx, q, waiting, sessionPageEntries)
		if err != nil {
			return 0, err
		}
		rows, waiting = rows+int64(len(found)), unfinished
	}
	return rows, nil
}

// retry sends a statement again that can succeed later, keyCountTries times at most.
func (count *KeyCount) retry(ctx context.Context, send func() error) error {
	for tries := 1; ; tries++ {
		err := send()
		if err == nil || !keyCountPasses(ctx, err) || tries == keyCountTries {
			return err
		}
		count.Repeated++
	}
}

func limitStatement(ctx context.Context, conn *pgx.Conn, limit time.Duration) error {
	_, err := conn.Exec(ctx, fmt.Sprintf("set statement_timeout = %d", limit.Milliseconds()))
	return err
}

func (count *KeyCount) add(ctx context.Context, conn *pgx.Conn, limit time.Duration, statement string, args ...any) error {
	if err := limitStatement(ctx, conn, limit); err != nil {
		return err
	}
	var rows, unfinished, differs, elsewhere, unjudged int64
	if err := conn.QueryRow(ctx, statement, args...).Scan(&rows, &unfinished, &differs, &elsewhere, &unjudged); err != nil {
		return err
	}
	count.Rows, count.Unfinished = count.Rows+rows, count.Unfinished+unfinished
	count.Differs, count.Elsewhere, count.Unjudged = count.Differs+differs, count.Elsewhere+elsewhere, count.Unjudged+unjudged
	return nil
}

// keyCountPasses says whether the same statement can succeed later: its time was up, somebody held a lock, or the replay on a
// replica cancelled it.
func keyCountPasses(ctx context.Context, err error) bool {
	state := ReadSQLState(err)
	return ctx.Err() == nil && (state.Is(pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable) || state.TransactionRollback())
}

// ErrReplicaBehind is a read replica that has not replayed what its primary wrote up to the asked time.
var ErrReplicaBehind = errors.New("the read replica has not replayed what the primary wrote before the count's start")

// AwaitReplay waits until conn shows every write that its database's primary committed before the call, for limit at most.
// On a primary it waits for nothing. A replica shows a time only with a commit, and the servers' heartbeats commit all the time.
func AwaitReplay(ctx context.Context, conn *pgx.Conn, c clock.Clock, limit time.Duration) error {
	var now time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return fmt.Errorf("read the database's time: %w", err)
	}
	return awaitReplay(ctx, c, limit, now, func() (replica bool, replayed *time.Time, err error) {
		err = conn.QueryRow(ctx, `select pg_is_in_recovery(), pg_last_xact_replay_timestamp()`).Scan(&replica, &replayed)
		return replica, replayed, err
	})
}

func awaitReplay(ctx context.Context, c clock.Clock, limit time.Duration, since time.Time, read func() (bool, *time.Time, error)) error {
	began := c.Now()
	for {
		replica, replayed, err := read()
		switch {
		case err != nil:
			return fmt.Errorf("read how far the replica has replayed: %w", err)
		case !replica || replayed != nil && !replayed.Before(since):
			return nil
		case c.Now().Sub(began) >= limit:
			shown := "nothing yet"
			if replayed != nil {
				shown = "commits up to " + replayed.UTC().Format(time.RFC3339)
			}
			return fmt.Errorf("%w: after %s it shows %s, and the start was %s", ErrReplicaBehind, limit, shown, since.UTC().Format(time.RFC3339))
		}
		if err := c.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

// ReplicaState says how conn's database stands as a read replica: how far it lags behind its primary, and how many
// statements its replay has cancelled so far. It is empty on a primary.
func ReplicaState(ctx context.Context, q Queryer) (string, error) {
	var state string
	err := q.QueryRow(ctx, `select case when pg_is_in_recovery() then format('a read replica, %s behind its primary; its replay has cancelled %s statements so far',
			coalesce((clock_timestamp() - pg_last_xact_replay_timestamp())::text, 'an unknown time'),
			(select c.confl_tablespace + c.confl_lock + c.confl_snapshot + c.confl_bufferpin + c.confl_deadlock from pg_stat_database_conflicts c where c.datname = current_database()))
		else '' end`).Scan(&state)
	if err != nil {
		return "", fmt.Errorf("read how the replica stands: %w", err)
	}
	return state, nil
}
