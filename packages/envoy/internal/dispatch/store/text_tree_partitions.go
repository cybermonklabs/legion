package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// textTreeEnsureLockTimeout bounds each lock a waiting ensure (EnsureTextTreePartition) waits
	// for: the advisory lock another ensure holds, and SHARE UPDATE EXCLUSIVE on text_trees for its
	// ATTACH, which a retention's detach or FINALIZE in another process holds for at most
	// textTreeDetachStatementTimeout. A step-off boot and envoy-dispatch migrate try again after it
	// (cmd/dispatch). A store's ensure waits for neither (ensureTextTreePartition).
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
	// textTreeDropTries and textTreeDropBackoff are how often the retention tries a drop or a detach
	// whose lock another session holds, and the first pause between two tries, doubled after each:
	// every try waits for nothing (dropDetachedTextTreeTable) or for one lock timeout of the
	// detach's (detachTextTreePartition), and the pause holds no transaction open. A drop or a
	// detach still refused after them is the next pass's.
	textTreeDropTries   = 5
	textTreeDropBackoff = time.Second
	// textTreeDropStatementTimeout bounds the retention's DROP of a detached table, whose time is the
	// unlink of the table's files at commit: 20.9 s for a 136 GB partition on a copy of production,
	// whose legacy partition holds 229.6 GB.
	textTreeDropStatementTimeout = 10 * time.Minute
)

// TextTreeRetentionApplicationName is the application_name of the connection the display tree
// fill's retention drops a detached partition table on (dropDetachedTextTreeTable), which the
// transaction log reads to leave that one DROP out (textTreeRetentionDrop).
const TextTreeRetentionApplicationName = "dispatch-text-tree-retention"

// ErrTextTreePartitionRepairBusy is what a repair of a detach-pending partition answers when another
// session holds TextTreePartitionLockKey: another process is repairing it, or changing the
// partitions. The repair is skipped; its caller - a step-off boot or envoy-dispatch migrate, which
// tries again within its window, or the fill pass, whose next pass does - tries again later.
var ErrTextTreePartitionRepairBusy = errors.New("another session holds the display tree partition key, repairing a pending partition or changing the partitions; try again")

// ErrTextTreeStoreSkipped is what a store of display trees answers where no attached partition
// covers its version and making one would wait for a lock another session holds, or drop a
// standalone table of the partition's name. The trees are a cache that a reader rebuilds from the
// markdown, so the store is skipped, and envoy-dispatch migrate, a step-off boot or the display tree
// fill makes the partition (EnsureTextTreePartition).
var ErrTextTreeStoreSkipped = errors.New("the store of display trees is skipped: its version's partition needs a lock another session holds or a drop of a standalone table, which envoy-dispatch migrate, a step-off boot or the display tree fill makes")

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
// It serves every store of a tree, a request's, a row-writing loop's and the fill's, and its ensure
// waits for nothing another session holds (tryTextTreePartition): where the partition key or the
// ATTACH's lock is held, or a standalone table holds the partition's name, it answers
// ErrTextTreeStoreSkipped at once. It never repairs a detach-pending partition either: where only
// such a partition covers version it returns at once with an error that names it, since FINALIZE
// waits for every older snapshot in the database and would hold a connection of pool for as long.
// envoy-dispatch migrate, a step-off boot and the fill pass make and repair partitions
// (EnsureTextTreePartition).
func InsertTextTrees(ctx context.Context, pool *Pool, version int, insert func(context.Context) error) error {
	if err := ensureTextTreePartitionOnce(ctx, pool, version); err != nil {
		return err
	}
	err := insert(ctx)
	if !isNoTextTreePartition(err) {
		return err
	}
	pool.textTreeVersions().forget(version)
	if err := tryTextTreePartition(ctx, pool, version); err != nil {
		return err
	}
	return insert(ctx)
}

// ensureTextTreePartitionOnce is a store's ensure (tryTextTreePartition) for a version pool's set of
// ensured versions does not hold, and nothing for one it holds.
func ensureTextTreePartitionOnce(ctx context.Context, pool *Pool, version int) error {
	if pool.textTreeVersions().holds(version) {
		return nil
	}
	return tryTextTreePartition(ctx, pool, version)
}

// errTextTreeNameHeld rolls an ensure's transaction back when a standalone table holds the name of
// the partition it would make.
var errTextTreeNameHeld = errors.New("a standalone table holds the partition's name")

// errTextTreeKeyHeld rolls a store's ensure back when another session holds the partition key.
var errTextTreeKeyHeld = errors.New("another session holds the partition key")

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
// It is the plain ensure (ensureTextTreePartition, below), waiting for the locks it takes, with the
// repair of a detach-pending partition on top, so only envoy-dispatch migrate, a step-off boot and
// the fill pass call it, work that is already single and off the request path; a store runs a try
// of its own, which waits for no lock (tryTextTreePartition, InsertTextTrees).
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

// ensureTextTreePartition is the plain ensure of the boot and the fill pass: it records version in
// pool's set of ensured versions where an attached partition covers it or once it has made one,
// waiting for the partition key and the ATTACH's lock under textTreeEnsureLockTimeout. Where only a
// pending partition covers version it answers at once with an error wrapping textTreePendingError,
// naming the partition, taking no key and running no FINALIZE.
//
// It first reads the partitions from the catalog, and returns at once where an attached one covers
// version. Otherwise it runs under TextTreePartitionLockKey (withTextTreePartitionKey) and makes the
// table with `create table ... (like public.text_trees including all)` and attaches it, the two in
// one pipelined batch, so that its xid window holds that batch and its COMMIT, and on a keyed
// request whose handler still runs one statement more: the request's commit step
// (WithBeforeCommit), which the detached store's context keeps and the transaction takes before its
// COMMIT. The attach takes SHARE UPDATE EXCLUSIVE on text_trees - no plain read or write conflicts
// with it - and ACCESS EXCLUSIVE on the new, empty table. CREATE TABLE ... PARTITION OF is not
// used: it takes ACCESS EXCLUSIVE on text_trees.
//
// A standalone table of the partition's name - retention detached it and its pass ended before the
// DROP, and a rollback needs the version again - holds rows of the version, a cache: the ensure
// rolls its transaction back and attaches that table again with its rows
// (attachPendingTextTreePartitionAgain), holding no transaction meanwhile, and starts again, at most
// three tries. The detach left on it the CHECK constraint of its bound, so the attach reads no row.
// Only the display tree fill's retention drops a table (dropDetachedTextTreeTable).
func ensureTextTreePartition(ctx context.Context, pool *Pool, version int) error {
	name := textTreePartitionName(version)
	for range 3 {
		err := ensureTextTreePartitionTry(ctx, pool, version, name, true)
		if !errors.Is(err, errTextTreeNameHeld) {
			return ensuredTextTreePartition(pool, version, err)
		}
		if err := attachPendingTextTreePartitionAgain(ctx, pool, TextTreePartition{Name: name, From: version, To: version + 1}); err != nil {
			return fmt.Errorf("make the partition of display tree version %d: attach again the standalone table %s that holds its name: %w", version, name, err)
		}
	}
	return fmt.Errorf("make the partition of display tree version %d: no attached partition covers it after three tries", version)
}

// tryTextTreePartition is a store's ensure, which runs on the request path: one try of the plain
// ensure that waits for nothing another session holds, in its transaction or out of it. It tries
// the key and takes the ATTACH's lock under a 1 ms lock_timeout, and it neither attaches again nor
// drops a standalone table of the partition's name: the attach waits for that table's locks, and a
// DROP waits for them too and unlinks the table's files at its commit. A refusal or a standalone
// table of the name answers ErrTextTreeStoreSkipped, and the fill pass's ensure attaches the table
// again.
func tryTextTreePartition(ctx context.Context, pool *Pool, version int) error {
	err := ensureTextTreePartitionTry(ctx, pool, version, textTreePartitionName(version), false)
	if errors.Is(err, errTextTreeNameHeld) || errors.Is(err, errTextTreeKeyHeld) || IsLockNotAvailable(err) {
		return fmt.Errorf("make the partition of display tree version %d: %w: %w", version, err, ErrTextTreeStoreSkipped)
	}
	return ensuredTextTreePartition(pool, version, err)
}

// ensuredTextTreePartition is what an ensure of version answers after a try that answered err: nil
// where err is nil, once version is in pool's set of ensured versions, and otherwise err with the
// version it was made for.
func ensuredTextTreePartition(pool *Pool, version int, err error) error {
	switch {
	case err == nil:
		pool.textTreeVersions().add(version)
		return nil
	case errors.As(err, new(textTreePendingError)):
		return fmt.Errorf("make the partition of display tree version %d: %w: envoy-dispatch migrate, a step-off boot or the display tree fill finishes its detach", version, err)
	default:
		return fmt.Errorf("make the partition of display tree version %d: %w", version, err)
	}
}

// ensureTextTreePartitionTry is one try of an ensure (ensureTextTreePartition,
// tryTextTreePartition): nil where an attached partition covers version, a textTreePendingError
// where only a pending one does, and otherwise the keyed make (ensureTextTreePartitionInTx). The
// first read of the partitions takes no key, so a store at a covered or pending version never meets
// the key or a repair that holds it.
func ensureTextTreePartitionTry(ctx context.Context, pool *Pool, version int, name string, waits bool) error {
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
	return ensureTextTreePartitionInTx(ctx, pool, version, name, waits)
}

// txBeginner is what begins a transaction: a Pool, or one connection of it.
type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// withTextTreePartitionKey runs inTx in one transaction of db, after it takes
// TextTreePartitionLockKey and reads the partitions of text_trees, which it passes to inTx; an error
// of inTx rolls the transaction back. Where waits holds it waits for the key and runs under a
// lock_timeout of textTreeEnsureLockTimeout; without it, it tries the key, answering
// errTextTreeKeyHeld where another session holds it, and runs under a lock_timeout of 1 ms, so it
// waits for no lock in its transaction. The transaction is READ COMMITTED, the pool's default: under
// REPEATABLE READ the catalog read would use a snapshot taken before the key's wait, and miss a
// partition the key's last holder made. On a connection that holds the key at session level already
// (withTextTreePartitionKeyHeld), the transaction's take of it returns at once.
func withTextTreePartitionKey(ctx context.Context, db txBeginner, waits bool, inTx func(tx pgx.Tx, partitions []TextTreePartition) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if !waits {
			if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
				return err
			}
			var taken bool
			if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, TextTreePartitionLockKey).Scan(&taken); err != nil {
				return fmt.Errorf("try the partition key: %w", err)
			}
			if !taken {
				return errTextTreeKeyHeld
			}
		} else {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeEnsureLockTimeout.Milliseconds())); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, TextTreePartitionLockKey); err != nil {
				return fmt.Errorf("take the partition key: %w", err)
			}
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

// attachTextTreePartition attaches the table name to text_trees for the versions from from (MINVALUE
// where from is math.MinInt, the legacy partition's) up to to, not including it.
func attachTextTreePartition(ctx context.Context, tx pgx.Tx, name string, from, to int) error {
	_, err := tx.Exec(ctx, attachTextTreePartitionSQL(name, from, to))
	return err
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
// holds name; without waits, errTextTreeKeyHeld where another session holds the key, and 55P03 where
// the attach or the create met a lock held.
func ensureTextTreePartitionInTx(ctx context.Context, pool *Pool, version int, name string, waits bool) error {
	return withTextTreePartitionKey(ctx, pool, waits, func(tx pgx.Tx, partitions []TextTreePartition) error {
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
		// The create and the attach go as one pipelined batch: the create gives the transaction its
		// xid, and a statement sent after it inside that window would hold back every reader's
		// snapshot for a round trip more (the INFRA-636 window shape, which the api's route tests
		// hold a request-path ensure to). Postgres runs the batch's two statements in order, and the
		// attach does not run where the create failed. The window is the batch and the COMMIT, and on a
		// keyed request whose handler still runs one statement more: the detached store's context keeps
		// the request's commit step (WithBeforeCommit), which this transaction takes before its COMMIT.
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
		err := withTextTreePartitionKey(ctx, conn, true, func(tx pgx.Tx, partitions []TextTreePartition) error {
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

// dropDetachedTextTreeTable drops the standalone table name, which a retention pass detached
// (DETACH ... CONCURRENTLY, FINALIZE), and answers whether it dropped it: false and no error where
// the table is attached, pending or not, or gone already. It is the display tree fill's retention's
// alone, under the fill's lease (DropTextTreePartitionsBelow), never a request's or the boot's.
//
// Every lock it takes it tries, outside any transaction it holds open: on one connection named
// TextTreeRetentionApplicationName it takes TextTreePartitionLockKey at session level with
// pg_try_advisory_lock, which every attach of a partition takes too, so no attach can make the table
// a partition between the read that finds it standalone and the DROP; it reads that, and the
// table's size, in a statement of its own; and it sends the DROP alone, an implicit transaction under
// a lock_timeout of 1 ms and a statement_timeout of textTreeDropStatementTimeout. A key another
// session holds, or a lock of the table, its TOAST relation or its indexes another session holds
// (an autovacuum of the detached table), ends that try having taken nothing, and the drop tries
// again after textTreeDropBackoff, doubled after each refusal, textTreeDropTries times in all; past
// that it answers the last refusal, 55P03 or ErrTextTreePartitionRepairBusy, which the pass skips
// for its next one.
//
// The DROP's transaction ends with the unlink of the table's files at its commit: 20.9 s for a
// 136 GB partition on a copy of production. The transaction log leaves that one transaction out
// (textTreeRetentionDrop) and this logs it as maintenance, with its length and the table's size
// (TextTreeRetentionDropLine).
func dropDetachedTextTreeTable(ctx context.Context, pool *Pool, name string) (bool, error) {
	backoff := textTreeDropBackoff
	for try := 1; ; try++ {
		dropped, err := dropDetachedTextTreeTableOnce(ctx, pool, name)
		refused := errors.Is(err, ErrTextTreePartitionRepairBusy) || IsLockNotAvailable(err)
		if !refused || try == textTreeDropTries {
			return dropped, err
		}
		slog.Info(TextTreeRetentionWaitLine, "table", name, "try", try, "error", err)
		pause := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			pause.Stop()
			return false, ctx.Err()
		case <-pause.C:
		}
		backoff *= 2
	}
}

// dropDetachedTextTreeTableOnce is one try of dropDetachedTextTreeTable.
func dropDetachedTextTreeTableOnce(ctx context.Context, pool *Pool, name string) (dropped bool, err error) {
	table := pgx.Identifier{"public", name}.Sanitize()
	err = withTextTreePartitionKeyHeld(ctx, pool, func(conn *pgxpool.Conn) error {
		return asTextTreeRetention(ctx, conn, func() error {
			var standalone bool
			var size int64
			if err := conn.QueryRow(ctx, `select exists(select from pg_class where oid = to_regclass($1) and relkind = 'r')
				and not exists(select from pg_inherits where inhrelid = to_regclass($1)),
				coalesce(pg_total_relation_size(to_regclass($1)), 0)`, table).Scan(&standalone, &size); err != nil {
				return fmt.Errorf("read whether %s is standalone: %w", name, err)
			}
			if !standalone {
				return nil
			}
			began := time.Now()
			if _, err := conn.Exec(withDetachedTextTreeDrop(ctx), `drop table `+table); err != nil {
				return err
			}
			dropped = true
			slog.Info(TextTreeRetentionDropLine, "table", name, "bytes", size, "held_ms", time.Since(began).Milliseconds())
			return nil
		})
	})
	if err != nil {
		return false, fmt.Errorf("drop %s: %w", name, err)
	}
	return dropped, nil
}

// TextTreeRetentionDropLine is the maintenance line of the retention's DROP of a detached partition
// table, with the table, its size in bytes and the DROP's length to its commit;
// TextTreeRetentionDetachLine is that of its DETACH ... CONCURRENTLY or FINALIZE, with its length;
// and TextTreeRetentionWaitLine is that of a try of either that a lock another session holds
// refused, which the pass tries again after a pause.
const (
	TextTreeRetentionDropLine   = "dispatch: display tree retention dropped a detached partition table (maintenance)"
	TextTreeRetentionDetachLine = "dispatch: display tree retention detached a partition (maintenance)"
	TextTreeRetentionWaitLine   = "dispatch: display tree retention found a lock held; it tries again after a pause (maintenance)"
)

// asTextTreeRetention runs fn with conn named TextTreeRetentionApplicationName and under a
// lock_timeout of 1 ms and a statement_timeout of textTreeDropStatementTimeout, each a session SET,
// since a DROP sent alone runs in no transaction block of its own, and gives the connection its own
// name and bounds back after it. A connection whose RESET fails is closed rather than given back.
func asTextTreeRetention(ctx context.Context, conn *pgxpool.Conn, fn func() error) error {
	for _, set := range []string{
		`select set_config('application_name', '` + TextTreeRetentionApplicationName + `', false)`,
		`set lock_timeout = 1`,
		fmt.Sprintf(`set statement_timeout = %d`, textTreeDropStatementTimeout.Milliseconds()),
	} {
		if _, err := conn.Exec(ctx, set); err != nil {
			return err
		}
	}
	runErr := fn()
	resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, reset := range []string{`reset application_name`, `reset lock_timeout`, `reset statement_timeout`} {
		if _, err := conn.Exec(resetCtx, reset); err != nil {
			_ = conn.Conn().Close(resetCtx)
			return errors.Join(runErr, fmt.Errorf("reset the connection's name and timeouts: %w", err))
		}
	}
	return runErr
}

// The ways a detach of a partition of text_trees is written (detachTextTreePartition).
const (
	detachConcurrently = "concurrently"
	detachFinalize     = "finalize"
)

// detachTextTreePartition is the retention's detach of the partition name with how -
// detachConcurrently, or detachFinalize to finish a detach left pending - on one connection of pool
// named TextTreeRetentionApplicationName (detachTextTreePartitionOn). It is maintenance of the
// concurrent index build's kind: it runs in no transaction block of its own, each of its lock
// waits ends at withDetachTimeouts' lock timeout, and a wait that ends there (55P03) is tried again
// after textTreeDropBackoff, doubled each time, textTreeDropTries times in all, with no transaction
// open in the pause. The transaction log leaves it out on that connection
// (textTreeRetentionDetach), and it is logged as maintenance with its length
// (TextTreeRetentionDetachLine), each refused try too (TextTreeRetentionWaitLine). A detach whose
// first step committed before a wait ended is pending, which the next pass finishes.
func detachTextTreePartition(ctx context.Context, pool *Pool, name, how string) error {
	backoff := textTreeDropBackoff
	for try := 1; ; try++ {
		began := time.Now()
		err := detachTextTreePartitionNamed(ctx, pool, name, how)
		if err == nil {
			slog.Info(TextTreeRetentionDetachLine, "table", name, "how", how, "held_ms", time.Since(began).Milliseconds())
			return nil
		}
		if !IsLockNotAvailable(err) || try == textTreeDropTries {
			return err
		}
		// A wait that ended after the detach's first step committed left it pending, which a
		// DETACH ... CONCURRENTLY refuses (55000): the next pass finishes it under the partition key.
		var pending bool
		readErr := pool.QueryRow(ctx, `select coalesce((select inhdetachpending from pg_inherits where inhrelid = to_regclass($1)), false)`,
			pgx.Identifier{"public", name}.Sanitize()).Scan(&pending)
		if readErr != nil {
			return errors.Join(err, fmt.Errorf("read whether %s is pending: %w", name, readErr))
		}
		if pending {
			return err
		}
		slog.Info(TextTreeRetentionWaitLine, "table", name, "how", how, "try", try, "waited_ms", time.Since(began).Milliseconds(), "error", err)
		pause := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			pause.Stop()
			return ctx.Err()
		case <-pause.C:
		}
		backoff *= 2
	}
}

// detachTextTreePartitionNamed is one try of detachTextTreePartition, on a connection it names
// TextTreeRetentionApplicationName for the try and gives its own name back after; a connection whose
// RESET fails is closed rather than given back.
func detachTextTreePartitionNamed(ctx context.Context, pool *Pool, name, how string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select set_config('application_name', '`+TextTreeRetentionApplicationName+`', false)`); err != nil {
		return err
	}
	runErr := detachTextTreePartitionOn(ctx, conn, name, how)
	resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(resetCtx, `reset application_name`); err != nil {
		_ = conn.Conn().Close(resetCtx)
		return errors.Join(runErr, fmt.Errorf("reset the connection's name: %w", err))
	}
	return runErr
}

// detachTextTreePartitionOn detaches the partition name with how on conn, under withDetachTimeouts.
// A table that is no partition any more (42P01, "is not a partition of relation") was detached by
// someone else, and is no error: the pass goes on to the drop.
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
// Every DROP is the tried drop of a table pg_inherits shows detached (dropDetachedTextTreeTable),
// and every detach and FINALIZE is bounded by textTreeDetachLockTimeout and
// textTreeDetachStatementTimeout and tried again after a pause where a lock wait ended at its
// timeout (detachTextTreePartition). A detach or FINALIZE that still fails ends the pass with its
// error, the partition left pending for the next pass. Two passes do not run at once: retention
// runs inside the display tree fill's pass, under its lease, and nowhere else.
func DropTextTreePartitionsBelow(ctx context.Context, pool *Pool, bound int) (dropped, skipped []string, err error) {
	drop := func(name string) error {
		gone, err := dropDetachedTextTreeTable(ctx, pool, name)
		switch {
		case err == nil && gone:
			dropped = append(dropped, name)
		case IsLockNotAvailable(err), errors.Is(err, ErrTextTreePartitionRepairBusy):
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
