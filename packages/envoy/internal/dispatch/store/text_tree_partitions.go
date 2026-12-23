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

// text_trees, the stored display trees (texttrees), is partitioned by range of display-tree version
// (migration 20261221081302, dispatch://INFRA-9244): text_trees_legacy holds every version below the
// bound the table held when the migration ran, and each later version N has a partition of its own,
// text_trees_v<N>, for N to N+1, which EnsureTextTreePartition makes. Retention retires a version by
// detaching its partition concurrently and dropping it (DropTextTreePartitionsBelow), which reads
// none of its rows and leaves no dead tuple for a vacuum: deleting a version of 2.3M trees row by row
// read 8.3M blocks, and the vacuums of its TOAST read 11M more and wrote 63-75 GB of WAL.

// TextTreePartitionLockKey ("TTREPART") serializes the ensures of text_trees' version partitions
// (EnsureTextTreePartition): without it, two sessions making one version's partition at once both
// create the table and one fails on pg_type's unique key. A repair of a detach-pending partition
// holds it at session level (withTextTreePartitionKeyHeld). Exported for a test that holds it to
// keep a repair waiting.
const TextTreePartitionLockKey int64 = 0x5454524550415254

const (
	// textTreeEnsureLockTimeout bounds each lock an ensure waits for: the advisory lock another
	// ensure holds, and SHARE UPDATE EXCLUSIVE on text_trees for its ATTACH, which a retention's
	// detach or FINALIZE in another process holds for at most textTreeDetachStatementTimeout. A
	// step-off boot and envoy-dispatch migrate try again after it (cmd/dispatch).
	textTreeEnsureLockTimeout = 500 * time.Millisecond
	// textTreeDetachStatementTimeout and textTreeDetachLockTimeout are the statement_timeout and the
	// lock_timeout of the retention's and the repairs' DETACH ... CONCURRENTLY and FINALIZE
	// (withDetachTimeouts). Each holds SHARE UPDATE EXCLUSIVE on text_trees while it waits - the
	// first step behind an anti-wraparound autovacuum of the partition, the last behind a transaction
	// that read the partition by name, FINALIZE behind every older snapshot in the database, and
	// FINALIZE ACCESS EXCLUSIVE on the pending partition too - which holds back an ensure's ATTACH
	// and its make under the partition key; those time out at textTreeEnsureLockTimeout and are tried
	// again, by a step-off boot or envoy-dispatch migrate for a minute. No read or store waits on
	// them: the read of the partitions opens no partition (TextTreePartitions). So they wait long,
	// and the lock timeout is set explicitly so a pool's own lock_timeout cannot cut a wait shorter:
	// a 2 s one made a detach beside a reader of a few seconds fail and leave the partition pending.
	//
	// Every wait of theirs is a lock wait, which the lock timeout bounds, each wait on its own: on a
	// lock of text_trees or of the partition, and the wait for older transactions, a ShareLock on
	// each one's virtualxid (pg_locks shows FINALIZE behind an old snapshot so on PostgreSQL 18.6,
	// wait event Lock/virtualxid, and lock_timeout ends it with 55P03). So each single wait ends at
	// the 14 s lock timeout with 55P03, which a step-off boot or envoy-dispatch migrate tries again
	// within its window and the fill and retention on their next pass. Besides their waits the two
	// statements do catalog work only, so the statement timeout is long, 55 s, under the 60 s window
	// in which a step-off boot or envoy-dispatch migrate tries its ensure again: it ends a statement
	// stuck in its own catalog work, or a rare chain of four or more lock waits, each ending just
	// under 14 s, that together pass 55 s, with 57014, which no caller tries again, since a statement
	// timeout can be a genuinely slow statement; the next fill pass repairs a partition left pending
	// that way. At 15 s it ended a FINALIZE that had waited 2 s for text_trees during its wait for an
	// old transaction, with 57014, and the boot gave up with most of its window left. A detach or
	// FINALIZE that times out leaves the partition pending, which the next fill or retention pass, or
	// the next try of a step-off boot or envoy-dispatch migrate, finishes.
	textTreeDetachStatementTimeout = 55 * time.Second
	textTreeDetachLockTimeout      = 14 * time.Second
	// textTreeDropLockTimeout bounds the guarded drop's wait for ACCESS EXCLUSIVE on the table it
	// drops. A table attached again meanwhile is read by this release's generic plans, which queue
	// behind that wait for at most this long. A guard that reaches it skips the table, and the next
	// pass tries again.
	textTreeDropLockTimeout = time.Second
	// textTreeDropStandaloneLockTimeout bounds the DROP's wait for the locks it takes beside the
	// table's, once the guard holds the table and has found it standalone: its TOAST relation and its
	// indexes, which no reader reaches any more, so only maintenance can hold them. An autovacuum of
	// the TOAST holds SHARE UPDATE EXCLUSIVE, and Postgres cancels a routine one for a waiter only
	// after deadlock_timeout (1 s), so this outlasts that. An anti-wraparound autovacuum is never
	// cancelled: a DROP that waits this long behind one is a skip, and the next pass tries again.
	textTreeDropStandaloneLockTimeout = 10 * time.Second
	// textTreeDropStatementTimeout bounds the guarded drop, whose time is the unlink of the table's
	// files at commit: 20.9 s for a 136 GB partition on a copy of production, whose legacy partition
	// holds 229.6 GB.
	textTreeDropStatementTimeout = 10 * time.Minute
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

// covers reports whether a row of version belongs in p's range.
func (p TextTreePartition) covers(version int) bool {
	return p.From <= version && version < p.To
}

// textTreePartitionName is the name of version's partition.
func textTreePartitionName(version int) string {
	return "text_trees_v" + strconv.Itoa(version)
}

// textTreePartitionBound reads a partition's bound as pg_get_expr(relpartbound) writes a range
// partition's on a single integer column.
var textTreePartitionBound = regexp.MustCompile(`^FOR VALUES FROM \((MINVALUE|-?\d+)\) TO \((-?\d+)\)$`)

// parseTextTreePartitionBound reads bound, as pg_get_expr(relpartbound) writes it, into its from
// (math.MinInt for MINVALUE) and its to. It refuses any other bound: a default partition, MAXVALUE,
// a list.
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

// isNoTextTreePartition reports whether err is Postgres refusing a row of text_trees that no
// partition covers: a store at a version whose partition nobody has made, or one retention dropped
// since. It is 23514 naming text_trees and no constraint; a CHECK violation names its partition
// and its constraint. The fields are read, not the message, which lc_messages translates.
func isNoTextTreePartition(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.CheckViolation) && state.PgError().TableName == "text_trees" && state.PgError().ConstraintName == ""
}

// textTreesPartitioningVersionList is the versions of the three migrations that partition
// text_trees (20261221081300_text_trees_legacy_check, 20261221081301_text_trees_legacy_validate and
// 20261221081302_text_trees_partitioned), written out as SQL lists them: the delete, the boot
// check's query and its refusal are built from it.
const textTreesPartitioningVersionList = "20261221081300, 20261221081301, 20261221081302"

// textTreesRollbackVersionsDelete deletes the versions of the three migrations that partition
// text_trees, so that the next migrations of a build that holds them run them again.
const textTreesRollbackVersionsDelete = "delete from public.schema_migrations where version in (" + textTreesPartitioningVersionList + ");"

// textTreesMigrationsDirectory is the repository directory that holds the partitioning migrations'
// down files. The image holds only the binary they are compiled into, so the refusal
// (CheckTextTreesPartitioned) sends an operator to a checkout for them.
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

// ensuredVersions is the set of display-tree versions one database is known to have a partition of
// text_trees for (Pool.textTreeVersions, which makes it).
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

// ensureTextTreePartitionOnce is the plain ensure (ensureTextTreePartition) for a version pool's
// set of ensured versions does not hold, and nothing for one it holds.
func ensureTextTreePartitionOnce(ctx context.Context, pool *Pool, version int) error {
	if pool.textTreeVersions().holds(version) {
		return nil
	}
	return ensureTextTreePartition(ctx, pool, version)
}

// errTextTreeNameHeld rolls an ensure's transaction back when a standalone table holds the name of
// the partition it would make.
var errTextTreeNameHeld = errors.New("a standalone table holds the partition's name")

// textTreePendingError is what an ensure finds when the only partition that covers its version is
// partition, whose detach is pending.
type textTreePendingError struct{ partition TextTreePartition }

func (e textTreePendingError) Error() string {
	return "only " + e.partition.Name + " covers it, and its detach is pending"
}

// coveringTextTreePartition is the partition of partitions that covers version - an attached one
// before a pending one - and whether one does.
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
	if err := ensureTextTreePartitionRepairing(ctx, pool, version, attachPendingTextTreePartitionAgain); err != nil {
		return err
	}
	// A preceding release can still attach a child during the roll. Repair those children
	// on boot and on fill passes, not on the request path.
	return secureExistingTextTreeRelations(ctx, pool)
}

// textTreeRepairsPerEnsure bounds the repairs one EnsureTextTreePartition runs, so a partition left
// pending again after each - a newer build's retention interrupted again each time - ends the
// ensure with the plain ensure's error instead of a loop. Each repair is followed by a plain ensure
// of up to three tries.
const textTreeRepairsPerEnsure = 3

// ensureTextTreePartitionRepairing is EnsureTextTreePartition with the repair it runs on a pending
// partition, repair.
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

// ensureTextTreePartition is the plain ensure, which a store runs: it records version in pool's set
// of ensured versions where an attached partition covers it or once it has made one. Where only a
// pending partition covers version it answers at once with an error wrapping textTreePendingError,
// naming the partition, taking no key and running no FINALIZE.
//
// It first reads the partitions from the catalog, and returns at once where an attached one covers
// version. Otherwise it runs under TextTreePartitionLockKey (withTextTreePartitionKey) and makes the
// table with `create table ... (like public.text_trees including all)`, gives it its policies and
// attaches it in one pipelined batch, so its xid window holds that batch and its COMMIT. On a keyed
// request whose handler still runs, the window includes one statement more: the request's commit step
// (WithBeforeCommit), which the detached store's context keeps and the transaction takes before its
// COMMIT. The attach takes SHARE UPDATE EXCLUSIVE on text_trees - no plain read or write conflicts
// with it - and ACCESS EXCLUSIVE on the new, empty table. CREATE TABLE ... PARTITION OF is not
// used: it takes ACCESS EXCLUSIVE on text_trees.
//
// A standalone table of the partition's name - retention detached it and its pass ended before the
// DROP, and a rollback needs the version again - holds rows that are a cache: the ensure rolls its
// transaction back, drops that table under the guard (guardedDropTextTreePartition) holding no
// connection meanwhile, and starts again, at most three tries.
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

// ensureTextTreePartitionTry is one try of ensureTextTreePartition: nil where an attached
// partition covers version, a textTreePendingError where only a pending one does, and otherwise
// the keyed make (ensureTextTreePartitionInTx). The first read of the partitions takes no key, so a
// store at a covered or pending version never waits for the key or for a repair that holds it.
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

// txBeginner is what begins a transaction: a Pool, or one connection of it.
type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// withTextTreePartitionKey runs inTx in one transaction of db under a lock_timeout of
// textTreeEnsureLockTimeout, after it takes TextTreePartitionLockKey and reads the partitions of
// text_trees, which it passes to inTx; an error of inTx rolls the transaction back. The transaction
// is READ COMMITTED, the pool's default: under REPEATABLE READ the catalog read would use a
// snapshot taken before the key's wait, and miss a partition the key's last holder made. On a
// connection that holds the key at session level already (withTextTreePartitionKeyHeld), the
// transaction's take of it returns at once.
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

// withTextTreePartitionKeyHeld runs fn on one connection of pool while that connection holds
// TextTreePartitionLockKey at session level, taken with pg_try_advisory_lock: one repair at a time
// across processes. Where another session holds the key it runs nothing and answers
// ErrTextTreePartitionRepairBusy.
//
// The key and the connection are given back in a defer, so an early return or a panic in fn never
// hands the pool a connection that still holds the key: duty.FreeSessionLock unlocks, and returns
// the connection only once Postgres answers that it was freed, and otherwise closes it, which ends
// the session and the key with it. A try that fails closes its connection out of the pool instead
// of releasing it (closeAndDrop, bounded at pgmigrate.LockTimeout like the store's own lock waits):
// Postgres may have granted the key before the statement failed, and an unlock could not tell that
// session from one that never took it, as Store.inMigrationLockTx says of the migration key.
func withTextTreePartitionKeyHeld(ctx context.Context, pool *Pool, fn func(conn *pgxpool.Conn) error) error {
	return holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, fn)
}

// textTreePartitionKeyTry takes TextTreePartitionLockKey at session level if no session holds it.
const textTreePartitionKeyTry = "select pg_try_advisory_lock($1)"

// holdTextTreePartitionKey is withTextTreePartitionKeyHeld with the statement that tries the key,
// try, which answers pg_try_advisory_lock's boolean.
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

const secureTextTreeRelationSQL = `select public.dispatch_secure_text_tree_relation($1)`

// The recovery command resets the partitioning migrations, not this policy migration. Its
// recorded version lets the repair tell a rebuilt parent from a pre-policy historical cut.
const textTreeParentPolicyVersion = 20261222210326

// secureExistingTextTreeRelations secures the current parent and children after migrations.
// A recovery can recreate the parent without rerunning its recorded policy migration. An old
// release can attach or detach children during a roll, so include detached tables by name.
// Only the function takes a table lock, on one relation per transaction.
func secureExistingTextTreeRelations(ctx context.Context, pool *Pool) error {
	rows, err := pool.Query(ctx, `
		select c.relname::text
		  from pg_catalog.pg_class c
		 where c.relnamespace = 'public'::regnamespace
		   and ((c.relname = 'text_trees' and c.relkind = 'p') or
		        (c.relkind = 'r' and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v-?[0-9]+$'
		          or exists (select from pg_catalog.pg_inherits i
		                      where i.inhparent = to_regclass('public.text_trees') and i.inhrelid = c.oid))))
		   and exists (select from public.schema_migrations where version = $1)
		   and exists (select from pg_catalog.pg_class p
		                where p.oid = to_regclass('public.text_trees') and p.relkind = 'p')
		   and (not c.relrowsecurity or 3 <> (select count(*) from pg_catalog.pg_policy p
		         where p.polrelid = c.oid and p.polname in ('viewer', 'other_roles', 'limited_reader')))
		 order by (c.relname = 'text_trees') desc, c.relname`, int64(textTreeParentPolicyVersion))
	if err != nil {
		return fmt.Errorf("list display-tree tables lacking row security: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read display-tree tables lacking row security: %w", err)
	}
	for _, name := range names {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeEnsureLockTimeout.Milliseconds())); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, secureTextTreeRelationSQL, name)
			return err
		}); err != nil {
			return fmt.Errorf("secure display-tree table %s: %w", name, err)
		}
	}
	return nil
}

// attachTextTreePartitionSQL is the statement attachTextTreePartition runs.
func attachTextTreePartitionSQL(name string, from, to int) string {
	lower := "minvalue"
	if from != math.MinInt {
		lower = strconv.Itoa(from)
	}
	return fmt.Sprintf(`alter table public.text_trees attach partition %s for values from (%s) to (%d)`,
		pgx.Identifier{"public", name}.Sanitize(), lower, to)
}

// ensureTextTreePartitionInTx is the keyed make of ensureTextTreePartition: a textTreePendingError
// where only a pending partition covers version, and errTextTreeNameHeld where a standalone table
// holds name.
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
		// CREATE gives the transaction its xid. Pipeline CREATE, policy installation and ATTACH
		// so the new table has its own policies before it becomes visible and no extra round trip
		// extends the xid window. On a keyed request the detached store's context keeps the
		// request's commit step (WithBeforeCommit), which this transaction takes before COMMIT.
		batch := &pgx.Batch{}
		batch.Queue(`create table ` + pgx.Identifier{"public", name}.Sanitize() + ` (like public.text_trees including all)`)
		batch.Queue(secureTextTreeRelationSQL, name)
		batch.Queue(attachTextTreePartitionSQL(name, version, version+1))
		results := tx.SendBatch(ctx, batch)
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("create %s: %w", name, err)
		}
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("secure %s: %w", name, err)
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

// finalizePendingTextTreePartition finishes the detach of the partition name with FINALIZE on conn
// (detachTextTreePartitionOn), where pg_inherits still holds it pending, and does nothing where
// another session finished it or it is gone. The caller holds the partition key.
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

// attachPendingTextTreePartitionAgain repairs p, a partition whose detach is pending: holding the
// partition key at session level on one connection (withTextTreePartitionKeyHeld), it finishes the
// detach with FINALIZE under the detach's timeouts (finalizePendingTextTreePartition), and then, in a
// transaction of the same connection under the key, attaches the same table again for its bound, so
// its version keeps its trees. Retention runs it for a pending partition its bound keeps, and the
// ensure of envoy-dispatch migrate, of a step-off boot and of the fill pass for a version only a
// pending partition covers. Where another session holds the key it answers
// ErrTextTreePartitionRepairBusy.
//
// FINALIZE, like a finished DETACH ... CONCURRENTLY, leaves on the table a CHECK constraint
// matching its bound (checked on PostgreSQL 18.6), so the ATTACH reads no row. Where a partition
// now covers any of p's range - a store at the version found none, and its ensure dropped the table
// and made a new one - or the table is gone or attached, it attaches nothing. An attach that fails
// ends the pass or the ensure; the table stays standalone, and the next ensure of its version drops
// it and makes the partition afresh.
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
			// Take the existing ATTACH locks in their usual order. The table is not visible
			// as a partition until commit, so its policies can be installed after ATTACH.
			if _, err := tx.Exec(ctx, attachTextTreePartitionSQL(p.Name, p.From, p.To)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, secureTextTreeRelationSQL, p.Name)
			return err
		})
		if err != nil {
			return fmt.Errorf("attach %s again: %w", p.Name, err)
		}
		return nil
	})
}

// errTextTreeAttached rolls a guarded drop back when the table it would drop is a partition.
var errTextTreeAttached = errors.New("the table is attached to text_trees")

// guardedDropTextTreePartition drops the standalone table name, in one transaction: under a
// lock_timeout of textTreeDropLockTimeout and a statement_timeout of textTreeDropStatementTimeout it
// takes ACCESS EXCLUSIVE on the table, and drops it only if pg_inherits does not hold it, which no
// ensure can change while that lock is held. Dropping by name alone would race an ensure that
// attaches a new table of the name between the read that found it standalone and the DROP, and a
// DROP of an attached partition takes ACCESS EXCLUSIVE on text_trees, holding every read and store
// behind it. It locks text_trees in no mode. The DROP itself waits up to
// textTreeDropStandaloneLockTimeout for the table's TOAST relation and indexes, which an autovacuum
// of the detached table can hold.
//
// It answers whether it dropped the table: false and no error where the table is attached, pending
// or not, or is gone already; false and the 55P03 error where a lock wait ended, which retention
// skips and an ensure answers.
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

// The ways a detach of a partition of text_trees is written (detachTextTreePartition).
const (
	detachConcurrently = "concurrently"
	detachFinalize     = "finalize"
)

// detachTextTreePartition detaches the partition name with how - detachConcurrently, or
// detachFinalize to finish a detach left pending - on one connection of pool
// (detachTextTreePartitionOn).
func detachTextTreePartition(ctx context.Context, pool *Pool, name, how string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return detachTextTreePartitionOn(ctx, conn, name, how)
}

// detachTextTreePartitionOn detaches the partition name with how on conn, under withDetachTimeouts.
// A table that is no partition any more (42P01, "is not a partition of relation") was detached by
// someone else, and is no error: the pass goes on to the guarded drop.
func detachTextTreePartitionOn(ctx context.Context, conn *pgxpool.Conn, name, how string) error {
	err := withDetachTimeouts(ctx, conn, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` `+how)
	if err != nil && !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return fmt.Errorf("detach %s %s: %w", name, how, err)
	}
	return nil
}

// withDetachTimeouts runs statement, a DETACH ... CONCURRENTLY or FINALIZE, on conn under a
// statement_timeout of textTreeDetachStatementTimeout and a lock_timeout of
// textTreeDetachLockTimeout (their comment says why). Both refuse to run in a transaction block, so
// the bounds are session SETs: it runs the two SETs, the statement and the two RESETs as separate
// statements, never one multi-statement string, which is an implicit transaction block. RESET gives
// back the pool's own bounds, startup parameters of its connections (TextTreeStatementTimeout; no
// lock_timeout); a connection whose RESET fails is closed rather than given back with a SET on it.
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

// standaloneTextTreeTables is the tables a retention pass that ended between a detach and its DROP
// can leave behind, by name: text_trees_legacy, and text_trees_v<N> with N below bound, that
// pg_inherits does not hold, the legacy table first and then by version.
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
	// version is the version a table's name carries - math.MinInt for the legacy table, which goes
	// first and is below every bound - or false for a version number the name does not hold.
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
