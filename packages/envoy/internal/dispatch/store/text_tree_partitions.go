package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TextTreePartitionLockKey ("TTREPART") serializes the ensures of text_trees' version partitions
// (EnsureTextTreePartition): without it, two sessions making one version's partition at once both
// create the table and one fails on pg_type's unique key. A repair of a detach-pending partition
// holds it at session level (withTextTreePartitionKeyHeld). Exported for a test that holds it to
// keep a repair waiting.
const TextTreePartitionLockKey int64 = 0x5454524550415254

const (
	textTreeEnsureLockTimeout         = 500 * time.Millisecond
	textTreeDetachStatementTimeout    = 55 * time.Second
	textTreeDetachLockTimeout         = 14 * time.Second
	textTreeDropLockTimeout           = time.Second
	textTreeDropStandaloneLockTimeout = 10 * time.Second
	textTreeDropStatementTimeout      = 10 * time.Minute
)

// ErrTextTreePartitionRepairBusy is what a repair of a detach-pending partition answers when another
// session holds TextTreePartitionLockKey: another process is repairing it, or changing the
// partitions. The repair is skipped; its caller - a step-off boot or envoy-dispatch migrate, which
// tries again within its window, or the fill pass, whose next pass does - tries again later.
var ErrTextTreePartitionRepairBusy = errors.New("another session holds the display tree partition key, repairing a pending partition or changing the partitions; try again")

// TextTreePartition is one partition of text_trees: its name, its bound - from From
// (math.MinInt for MINVALUE, the legacy partition's) up to To, not including it - and whether its
// detach is pending (pg_inherits.inhdetachpending), left so by a DETACH ... CONCURRENTLY that did
// not finish. A pending partition covers nothing: an insert into it fails, and an ATTACH over its
// range fails as an overlap.
type TextTreePartition struct {
	Name          string
	From          int
	To            int
	DetachPending bool
}

func (p TextTreePartition) covers(version int) bool {
	return p.From <= version && version < p.To
}

func textTreePartitionName(version int) string {
	return "text_trees_v" + strconv.Itoa(version)
}

var textTreePartitionBound = regexp.MustCompile(`^FOR VALUES FROM \((MINVALUE|-?\d+)\) TO \((-?\d+)\)$`)

func parseTextTreePartitionBound(bound string) (from, to int, err error) {
	match := textTreePartitionBound.FindStringSubmatch(bound)
	if match == nil {
		return 0, 0, fmt.Errorf("text_trees partition bound %q is no range of versions", bound)
	}
	if to, err = strconv.Atoi(match[2]); err != nil {
		return 0, 0, fmt.Errorf("text_trees partition bound %q: %w", bound, err)
	}
	if match[1] == "MINVALUE" {
		return math.MinInt, to, nil
	}
	if from, err = strconv.Atoi(match[1]); err != nil {
		return 0, 0, fmt.Errorf("text_trees partition bound %q: %w", bound, err)
	}
	return from, to, nil
}

// TextTreePartitions reads the partitions of text_trees and their bounds from the catalog, the
// legacy partition first and then by version. Before migration 20261221081302 text_trees has none.
// It writes each bound with pg_get_expr(relpartbound, 0): a bound refers to no column, so its text is
// the same as with the partition's oid, and pg_get_expr opens no relation for it. With the oid it
// opens each partition in ACCESS SHARE, and so waited behind a repair's FINALIZE, which holds ACCESS
// EXCLUSIVE on the pending partition for as long as it waits for older snapshots.
func TextTreePartitions(ctx context.Context, q Queryer) ([]TextTreePartition, error) {
	rows, err := q.Query(ctx, `
		select c.relname::text, pg_get_expr(c.relpartbound, 0), i.inhdetachpending
		  from pg_inherits i join pg_class c on c.oid = i.inhrelid
		 where i.inhparent = 'public.text_trees'::regclass`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of text_trees: %w", err)
	}
	partitions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TextTreePartition, error) {
		var p TextTreePartition
		var bound string
		if err := row.Scan(&p.Name, &bound, &p.DetachPending); err != nil {
			return p, err
		}
		from, to, err := parseTextTreePartitionBound(bound)
		if err != nil {
			return p, fmt.Errorf("partition %s: %w", p.Name, err)
		}
		p.From, p.To = from, to
		return p, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the partitions of text_trees: %w", err)
	}
	slices.SortFunc(partitions, func(a, b TextTreePartition) int { return cmp.Compare(a.From, b.From) })
	return partitions, nil
}

func isNoTextTreePartition(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.CheckViolation) && state.PgError().TableName == "text_trees" && state.PgError().ConstraintName == ""
}

const textTreesPartitioningVersionList = "20261221081300, 20261221081301, 20261221081302"

const textTreesRollbackVersionsDelete = "delete from public.schema_migrations where version in (" + textTreesPartitioningVersionList + ");"

const textTreesMigrationsDirectory = "packages/envoy/internal/dispatch/store/migrations"

// TextTreesRecoveryCommand runs, in one transaction, the three partitioning migrations' down files
// in a rollback's order (20261221081302's, 20261221081301's, then 20261221081300's) and then
// deletes their versions, under a 5 s lock_timeout, so that this build's next migrations
// (envoy-dispatch migrate, or a step-off boot) partition text_trees again. It serves every state a
// rollback leaves: all three files run, M3's alone, M3's and M2's, or any of them in another
// order, since each file changes nothing that the ones before it took back, and on a plain
// text_trees with no CHECK none of them changes anything. It is only for when a build that holds
// the three migrations is the deployment's target, though pods of the revert may still serve while
// that build rolls out; never while a revert build is the target: a revert keeps the three up
// files, so after the delete a revert build's next migrations run them again and partition
// text_trees under a build that cannot make a partition for a new version. Run it from
// textTreesMigrationsDirectory. CheckTextTreesPartitioned prints it, and
// 20261221081302_text_trees_partitioned.down.sql's header gives the same command.
const TextTreesRecoveryCommand = `psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261221081302_text_trees_partitioned.down.sql -f 20261221081301_text_trees_legacy_validate.down.sql -f 20261221081300_text_trees_legacy_check.down.sql -c "` + textTreesRollbackVersionsDelete + `"`

// CheckTextTreesPartitioned refuses the state a rollback of INFRA-9244 leaves: text_trees a plain
// table while schema_migrations records the migrations that partition it. A revert's forward
// migration leaves it, and so does a rollback by hand that ran some or all of the three down files
// but not the delete of their versions; one that ran M3's file and not M1's leaves M1's CHECK on the
// table too. In that state this build's migrations run nothing, its ensure can attach no partition
// (42809), and every store would fail, so envoy-dispatch migrate and every boot call it, a step-off
// boot right after its migrations, and stop on its error: a pod of this build recreated
// during a revert's roll fails until the revert replaces it. The error gives the recovery: the
// checkout of the repository at commit, this build's (empty where the binary records none), that
// holds the down files, the database's URL in DATABASE_URL, and last TextTreesRecoveryCommand,
// which leaves text_trees plain with no CHECK and deletes the versions in every such state, so this
// build's next migrations partition the table again.
func CheckTextTreesPartitioned(ctx context.Context, q Queryer, commit string) error {
	var kind string
	var recorded int
	if err := q.QueryRow(ctx, `select coalesce((select relkind::text from pg_class where oid = to_regclass('public.text_trees')), ''),
		(select count(*)::int from public.schema_migrations where version in (`+textTreesPartitioningVersionList+`))`).Scan(&kind, &recorded); err != nil {
		return fmt.Errorf("read whether text_trees is partitioned: %w", err)
	}
	if kind == "p" || recorded == 0 {
		return nil
	}
	source := "the commit this binary was built from (it records none: take the commit from the release that shipped it)"
	if commit != "" {
		source = "commit " + commit
	}
	return fmt.Errorf("text_trees is not partitioned (relkind %q) although schema_migrations records %d of the 3 migrations that partition it (%s): "+
		"a revert or a rollback by hand ran some or all of their down files, and this build stores display trees only in a partitioned text_trees. "+
		"To serve this build, run the three down files in order and then delete those versions, in one transaction, and run this build's migrations again (envoy-dispatch migrate, or a restart of a server without the migrate step): they partition text_trees again. "+
		"Each down file changes nothing that the ones before it already took back, so the command below serves whichever of them ran. "+
		"Run it only to start this build, never while a revert build is deployed: a revert keeps these three migrations, so after the delete its next migrations would run them again and partition text_trees under a build that cannot make a partition for a new version. "+
		"This image holds only the binary they are compiled into: take the files from %s in github.com/cybermonklabs/legion at %s, "+
		"and in that directory, with DATABASE_URL set to this database's URL, run: %s",
		kind, recorded, textTreesPartitioningVersionList, textTreesMigrationsDirectory, source, TextTreesRecoveryCommand)
}

type ensuredVersions struct {
	mu       sync.Mutex
	versions map[int]struct{}
}

func (e *ensuredVersions) holds(version int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, held := e.versions[version]
	return held
}

func (e *ensuredVersions) add(version int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.versions[version] = struct{}{}
}

func (e *ensuredVersions) forget(version int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.versions, version)
}

// InsertTextTrees runs insert, a statement that stores rows of text_trees at version, on pool,
// making the version's partition first where pool's set of ensured versions does not hold it. The
// set is per database (the pool TextTrees wraps shares it), so a store makes one catalog read per
// database before its first store at a version, and none after. An insert that still finds no
// partition covering it (isNoTextTreePartition) - retention dropped it since - forgets the version,
// makes the partition again and runs once more.
//
// It serves every store of a tree, a request's, a row-writing loop's and the fill's, and never
// repairs a detach-pending partition: where only such a partition covers version it returns at once
// with an error that names it, since FINALIZE waits for every older snapshot in the database and
// would hold a connection of pool for as long. envoy-dispatch migrate, a step-off boot and the fill
// pass repair it (EnsureTextTreePartition).
func InsertTextTrees(ctx context.Context, pool *Pool, version int, insert func(context.Context) error) error {
	if err := ensureTextTreePartitionOnce(ctx, pool, version); err != nil {
		return err
	}
	err := insert(ctx)
	if !isNoTextTreePartition(err) {
		return err
	}
	pool.textTreeVersions().forget(version)
	if err := ensureTextTreePartition(ctx, pool, version); err != nil {
		return err
	}
	return insert(ctx)
}

func ensureTextTreePartitionOnce(ctx context.Context, pool *Pool, version int) error {
	if pool.textTreeVersions().holds(version) {
		return nil
	}
	return ensureTextTreePartition(ctx, pool, version)
}

var errTextTreeNameHeld = errors.New("a standalone table holds the partition's name")

type textTreePendingError struct{ partition TextTreePartition }

func (e textTreePendingError) Error() string {
	return "only " + e.partition.Name + " covers it, and its detach is pending"
}

func coveringTextTreePartition(partitions []TextTreePartition, version int) (TextTreePartition, bool) {
	var pending *TextTreePartition
	for _, p := range partitions {
		if !p.covers(version) {
			continue
		}
		if !p.DetachPending {
			return p, true
		}
		pending = &p
	}
	if pending != nil {
		return *pending, true
	}
	return TextTreePartition{}, false
}

// EnsureTextTreePartition makes text_trees_v<version>, attached for version to version+1, unless an
// attached partition covers version already, and records version in pool's set of ensured versions.
// It is the plain ensure (ensureTextTreePartition, below) with the repair of a detach-pending
// partition on top, so only envoy-dispatch migrate, a step-off boot and the fill pass call it, work
// that is already single and off the request path; a store runs the plain ensure alone
// (InsertTextTrees).
//
// Where only a partition whose detach is pending covers version - a newer build's retention was
// interrupted detaching it, and a rollback brought back a build at that version - the plain ensure
// answers so, and this finishes the detach and attaches the same table again with its rows
// (attachPendingTextTreePartitionAgain, retention's own step for a pending partition its bound
// keeps), and runs the plain ensure again: at most textTreeRepairsPerEnsure repairs, after which it
// answers the plain ensure's last error. Where another session holds the partition key, it skips the
// repair and answers ErrTextTreePartitionRepairBusy.
func EnsureTextTreePartition(ctx context.Context, pool *Pool, version int) error {
	return ensureTextTreePartitionRepairing(ctx, pool, version, attachPendingTextTreePartitionAgain)
}

const textTreeRepairsPerEnsure = 3

func ensureTextTreePartitionRepairing(ctx context.Context, pool *Pool, version int, repair func(context.Context, *Pool, TextTreePartition) error) error {
	for repairs := 0; ; repairs++ {
		err := ensureTextTreePartition(ctx, pool, version)
		var pending textTreePendingError
		if !errors.As(err, &pending) || repairs == textTreeRepairsPerEnsure {
			return err
		}
		if err := repair(ctx, pool, pending.partition); err != nil {
			return fmt.Errorf("make the partition of display tree version %d: %s covers it, and its detach is pending: %w", version, pending.partition.Name, err)
		}
	}
}

func ensureTextTreePartition(ctx context.Context, pool *Pool, version int) error {
	name := textTreePartitionName(version)
	for range 3 {
		err := ensureTextTreePartitionTry(ctx, pool, version, name)
		switch {
		case err == nil:
			pool.textTreeVersions().add(version)
			return nil
		case errors.As(err, new(textTreePendingError)):
			return fmt.Errorf("make the partition of display tree version %d: %w: envoy-dispatch migrate, a step-off boot or the display tree fill finishes its detach", version, err)
		case errors.Is(err, errTextTreeNameHeld):
			if _, err := guardedDropTextTreePartition(ctx, pool, name); err != nil {
				return fmt.Errorf("make the partition of display tree version %d: drop the standalone table %s that holds its name: %w", version, name, err)
			}
		default:
			return fmt.Errorf("make the partition of display tree version %d: %w", version, err)
		}
	}
	return fmt.Errorf("make the partition of display tree version %d: no attached partition covers it after three tries", version)
}

func ensureTextTreePartitionTry(ctx context.Context, pool *Pool, version int, name string) error {
	partitions, err := TextTreePartitions(ctx, pool)
	if err != nil {
		return err
	}
	if p, covered := coveringTextTreePartition(partitions, version); covered {
		if p.DetachPending {
			return textTreePendingError{partition: p}
		}
		return nil
	}
	return ensureTextTreePartitionInTx(ctx, pool, version, name)
}

type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func withTextTreePartitionKey(ctx context.Context, db txBeginner, inTx func(tx pgx.Tx, partitions []TextTreePartition) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeEnsureLockTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, TextTreePartitionLockKey); err != nil {
			return fmt.Errorf("take the partition key: %w", err)
		}
		partitions, err := TextTreePartitions(ctx, tx)
		if err != nil {
			return err
		}
		return inTx(tx, partitions)
	})
}

func withTextTreePartitionKeyHeld(ctx context.Context, pool *Pool, fn func(conn *pgxpool.Conn) error) error {
	return holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, fn)
}

const textTreePartitionKeyTry = "select pg_try_advisory_lock($1)"

func holdTextTreePartitionKey(ctx context.Context, pool *Pool, try string, fn func(conn *pgxpool.Conn) error) (err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	var held bool
	if err := conn.QueryRow(ctx, try, TextTreePartitionLockKey).Scan(&held); err != nil {
		closeAndDrop(ctx, conn, pgmigrate.LockTimeout)
		return fmt.Errorf("take the partition key: %w", err)
	}
	if !held {
		conn.Release()
		return ErrTextTreePartitionRepairBusy
	}
	defer func() {
		if freeErr := duty.FreeSessionLock(conn, keyUnlock, TextTreePartitionLockKey); freeErr != nil && !errors.Is(freeErr, duty.ErrSessionClosed) {
			err = errors.Join(err, fmt.Errorf("release the partition key: %w", freeErr))
		}
	}()
	return fn(conn)
}

func attachTextTreePartition(ctx context.Context, tx pgx.Tx, name string, from, to int) error {
	_, err := tx.Exec(ctx, attachTextTreePartitionSQL(name, from, to))
	return err
}

func attachTextTreePartitionSQL(name string, from, to int) string {
	lower := "minvalue"
	if from != math.MinInt {
		lower = strconv.Itoa(from)
	}
	return fmt.Sprintf(`alter table public.text_trees attach partition %s for values from (%s) to (%d)`,
		pgx.Identifier{"public", name}.Sanitize(), lower, to)
}

func ensureTextTreePartitionInTx(ctx context.Context, pool *Pool, version int, name string) error {
	return withTextTreePartitionKey(ctx, pool, func(tx pgx.Tx, partitions []TextTreePartition) error {
		if p, covered := coveringTextTreePartition(partitions, version); covered {
			if p.DetachPending {
				return textTreePendingError{partition: p}
			}
			return nil
		}
		var held bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relname = $1)`, name).Scan(&held); err != nil {
			return fmt.Errorf("read whether %s exists: %w", name, err)
		}
		if held {
			return errTextTreeNameHeld
		}
		batch := &pgx.Batch{}
		batch.Queue(`create table ` + pgx.Identifier{"public", name}.Sanitize() + ` (like public.text_trees including all)`)
		batch.Queue(attachTextTreePartitionSQL(name, version, version+1))
		results := tx.SendBatch(ctx, batch)
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("create %s: %w", name, err)
		}
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("attach %s: %w", name, err)
		}
		if err := results.Close(); err != nil {
			return fmt.Errorf("create and attach %s: %w", name, err)
		}
		return nil
	})
}

func finalizePendingTextTreePartition(ctx context.Context, conn *pgxpool.Conn, name string) error {
	var pending bool
	if err := conn.QueryRow(ctx, `select coalesce((select inhdetachpending from pg_inherits where inhrelid = to_regclass($1)), false)`,
		pgx.Identifier{"public", name}.Sanitize()).Scan(&pending); err != nil {
		return fmt.Errorf("read whether %s is pending: %w", name, err)
	}
	if !pending {
		return nil
	}
	return detachTextTreePartitionOn(ctx, conn, name, detachFinalize)
}

func attachPendingTextTreePartitionAgain(ctx context.Context, pool *Pool, p TextTreePartition) error {
	return withTextTreePartitionKeyHeld(ctx, pool, func(conn *pgxpool.Conn) error {
		if err := finalizePendingTextTreePartition(ctx, conn, p.Name); err != nil {
			return err
		}
		err := withTextTreePartitionKey(ctx, conn, func(tx pgx.Tx, partitions []TextTreePartition) error {
			for _, other := range partitions {
				if other.From < p.To && p.From < other.To {
					return nil
				}
			}
			var standalone bool
			table := pgx.Identifier{"public", p.Name}.Sanitize()
			if err := tx.QueryRow(ctx, `select exists(select from pg_class where oid = to_regclass($1) and relkind = 'r')
				and not exists(select from pg_inherits where inhrelid = to_regclass($1))`, table).Scan(&standalone); err != nil {
				return fmt.Errorf("read whether %s is standalone: %w", p.Name, err)
			}
			if !standalone {
				return nil
			}
			return attachTextTreePartition(ctx, tx, p.Name, p.From, p.To)
		})
		if err != nil {
			return fmt.Errorf("attach %s again: %w", p.Name, err)
		}
		return nil
	})
}

var errTextTreeAttached = errors.New("the table is attached to text_trees")

func guardedDropTextTreePartition(ctx context.Context, pool *Pool, name string) (bool, error) {
	table := pgx.Identifier{"public", name}.Sanitize()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeDropLockTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local statement_timeout = %d`, textTreeDropStatementTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
			return err
		}
		var attached bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_inherits where inhrelid = to_regclass($1))`, table).Scan(&attached); err != nil {
			return err
		}
		if attached {
			return errTextTreeAttached
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeDropStandaloneLockTimeout.Milliseconds())); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `drop table `+table)
		return err
	})
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errTextTreeAttached), ReadSQLState(err).Is(pgerrcode.UndefinedTable):
		return false, nil
	default:
		return false, fmt.Errorf("drop %s: %w", name, err)
	}
}

const (
	detachConcurrently = "concurrently"
	detachFinalize     = "finalize"
)

func detachTextTreePartition(ctx context.Context, pool *Pool, name, how string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return detachTextTreePartitionOn(ctx, conn, name, how)
}

func detachTextTreePartitionOn(ctx context.Context, conn *pgxpool.Conn, name, how string) error {
	err := withDetachTimeouts(ctx, conn, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` `+how)
	if err != nil && !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return fmt.Errorf("detach %s %s: %w", name, how, err)
	}
	return nil
}

func withDetachTimeouts(ctx context.Context, conn *pgxpool.Conn, statement string) error {
	for _, set := range []string{
		fmt.Sprintf(`set statement_timeout = %d`, textTreeDetachStatementTimeout.Milliseconds()),
		fmt.Sprintf(`set lock_timeout = %d`, textTreeDetachLockTimeout.Milliseconds()),
	} {
		if _, err := conn.Exec(ctx, set); err != nil {
			return err
		}
	}
	_, runErr := conn.Exec(ctx, statement)
	resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, reset := range []string{`reset statement_timeout`, `reset lock_timeout`} {
		if _, err := conn.Exec(resetCtx, reset); err != nil {
			_ = conn.Conn().Close(resetCtx)
			return errors.Join(runErr, fmt.Errorf("reset the connection's timeouts: %w", err))
		}
	}
	return runErr
}

func standaloneTextTreeTables(ctx context.Context, pool *Pool, bound int) ([]string, error) {
	rows, err := pool.Query(ctx, `
		select c.relname::text from pg_class c join pg_namespace n on n.oid = c.relnamespace
		 where n.nspname = 'public' and c.relkind = 'r'
		   and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
		   and not exists (select from pg_inherits i where i.inhrelid = c.oid)`)
	if err != nil {
		return nil, fmt.Errorf("read the standalone text_trees tables: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the standalone text_trees tables: %w", err)
	}
	version := func(name string) (int, bool) {
		if name == "text_trees_legacy" {
			return math.MinInt, true
		}
		v, err := strconv.Atoi(strings.TrimPrefix(name, "text_trees_v"))
		return v, err == nil
	}
	below := make([]string, 0, len(names))
	for _, name := range names {
		if v, ok := version(name); ok && v < bound {
			below = append(below, name)
		}
	}
	slices.SortFunc(below, func(a, b string) int {
		va, _ := version(a)
		vb, _ := version(b)
		return cmp.Compare(va, vb)
	})
	return below, nil
}

// DropTextTreePartitionsBelow drops every partition of text_trees whose upper bound is at or below
// bound, reading none of their rows, and answers the tables it dropped and the ones it skipped,
// which the next pass tries again: a guarded drop that timed out on its lock, or a pending
// partition whose repair another process holds the partition key for.
//
//   - First the standalone tables a pass that ended between a detach and its DROP left behind
//     (standaloneTextTreeTables): a committed detach takes a table out of pg_inherits at once, so
//     nothing else would ever drop it.
//   - Then a partition whose detach is pending, finished with FINALIZE while this pass holds the
//     partition key at session level (withTextTreePartitionKeyHeld): only one partition can be
//     pending at a time, so it goes before any other is detached. One whose upper bound is at or
//     below bound is dropped; one the bound keeps - its detach was interrupted, and a rollback
//     brought back a build that reads its version - is attached again with its rows
//     (attachPendingTextTreePartitionAgain). Where another session holds the key, the partition is
//     skipped and the pass ends there: Postgres refuses to detach another partition while one is
//     pending (55000, "already pending detach").
//   - Then each attached partition whose upper bound is at or below bound, detached concurrently
//     and dropped.
//
// Every DROP is guarded (guardedDropTextTreePartition), and every detach and FINALIZE is bounded by
// textTreeDetachLockTimeout and textTreeDetachStatementTimeout. A detach or FINALIZE that fails ends
// the pass with its error, the partition left pending for the next pass. Two passes do not run at
// once: retention runs inside the display tree fill's pass, under its lease.
func DropTextTreePartitionsBelow(ctx context.Context, pool *Pool, bound int) (dropped, skipped []string, err error) {
	drop := func(name string) error {
		gone, err := guardedDropTextTreePartition(ctx, pool, name)
		switch {
		case err == nil && gone:
			dropped = append(dropped, name)
		case ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
			skipped = append(skipped, name)
		case err != nil:
			return err
		}
		return nil
	}
	standalone, err := standaloneTextTreeTables(ctx, pool, bound)
	if err != nil {
		return dropped, skipped, err
	}
	for _, name := range standalone {
		if err := drop(name); err != nil {
			return dropped, skipped, err
		}
	}
	partitions, err := TextTreePartitions(ctx, pool)
	if err != nil {
		return dropped, skipped, err
	}
	for _, p := range partitions {
		if !p.DetachPending {
			continue
		}
		var repaired error
		if p.To > bound {
			repaired = attachPendingTextTreePartitionAgain(ctx, pool, p)
		} else {
			repaired = withTextTreePartitionKeyHeld(ctx, pool, func(conn *pgxpool.Conn) error {
				return finalizePendingTextTreePartition(ctx, conn, p.Name)
			})
		}
		switch {
		case errors.Is(repaired, ErrTextTreePartitionRepairBusy):
			skipped = append(skipped, p.Name)
			return dropped, skipped, nil
		case repaired != nil:
			return dropped, skipped, repaired
		case p.To > bound:
			continue
		}
		if err := drop(p.Name); err != nil {
			return dropped, skipped, err
		}
	}
	for _, p := range partitions {
		if p.DetachPending || p.To > bound {
			continue
		}
		if err := detachTextTreePartition(ctx, pool, p.Name, detachConcurrently); err != nil {
			return dropped, skipped, err
		}
		if err := drop(p.Name); err != nil {
			return dropped, skipped, err
		}
	}
	return dropped, skipped, nil
}
