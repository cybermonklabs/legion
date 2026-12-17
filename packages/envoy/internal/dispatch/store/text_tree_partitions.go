package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// text_trees, the stored display trees (texttrees), is partitioned by range of display-tree version
// (migration 20261217203931, dispatch://INFRA-9244): text_trees_legacy holds every version below the
// bound the table held when the migration ran, and each later version N has a partition of its own,
// text_trees_v<N>, for N to N+1, which EnsureTextTreePartition makes. Retention retires a version by
// detaching its partition concurrently and dropping it (DropTextTreePartitionsBelow), which reads
// none of its rows and leaves no dead tuple for a vacuum: deleting a version of 2.3M trees row by row
// read 8.3M blocks, and the vacuums of its TOAST read 11M more and wrote 63-75 GB of WAL.

const (
	// textTreeEnsureLockTimeout bounds each lock an ensure waits for: the advisory lock another
	// ensure holds, and SHARE UPDATE EXCLUSIVE on text_trees for its ATTACH, which a retention's
	// detach or FINALIZE in another process holds for at most textTreeDetachTimeout. The boot tries
	// again after it (cmd/dispatch).
	textTreeEnsureLockTimeout = 500 * time.Millisecond
	// textTreeDetachTimeout is the statement_timeout of the retention's DETACH ... CONCURRENTLY and
	// FINALIZE. Each holds SHARE UPDATE EXCLUSIVE on text_trees while it waits - the first step behind
	// an anti-wraparound autovacuum of the partition, the last behind a transaction that read the
	// partition by name, FINALIZE behind every older snapshot in the database - which holds back an
	// ensure's ATTACH, so this bound is what keeps the boot's minute of retries clear. A detach that
	// reaches it leaves the partition pending for the next pass's FINALIZE.
	textTreeDetachTimeout = 15 * time.Second
	// textTreeDropLockTimeout bounds the guarded drop's wait for ACCESS EXCLUSIVE on the table it
	// drops. A table attached again meanwhile is read by this release's generic plans, which queue
	// behind that wait for at most this long. A guard that reaches it skips the table, and the next
	// pass tries again.
	textTreeDropLockTimeout = time.Second
	// textTreeDropStatementTimeout bounds the guarded drop, whose time is the unlink of the table's
	// files at commit: 20.9 s for a 136 GB partition on a copy of production, whose legacy partition
	// holds 229.6 GB.
	textTreeDropStatementTimeout = 10 * time.Minute
)

// TextTreePartition is one partition of text_trees: its name, its bound - from From (nil for
// MINVALUE, the legacy partition's) up to To, not including it - and whether its detach is pending
// (pg_inherits.inhdetachpending), left so by a DETACH ... CONCURRENTLY that did not finish. A
// pending partition covers nothing: an insert into it fails, and an ATTACH over its range fails as
// an overlap.
type TextTreePartition struct {
	Name          string
	From          *int
	To            int
	DetachPending bool
}

// covers reports whether a row of version belongs in p's range.
func (p TextTreePartition) covers(version int) bool {
	return (p.From == nil || *p.From <= version) && version < p.To
}

// textTreePartitionName is the name of version's partition.
func textTreePartitionName(version int) string {
	return "text_trees_v" + strconv.Itoa(version)
}

// textTreePartitionBound reads a partition's bound as pg_get_expr(relpartbound) writes a range
// partition's on a single integer column.
var textTreePartitionBound = regexp.MustCompile(`^FOR VALUES FROM \((MINVALUE|-?\d+)\) TO \((-?\d+)\)$`)

// parseTextTreePartitionBound reads bound, as pg_get_expr(relpartbound) writes it, into its from
// (nil for MINVALUE) and its to. It refuses any other bound: a default partition, MAXVALUE, a list.
func parseTextTreePartitionBound(bound string) (*int, int, error) {
	match := textTreePartitionBound.FindStringSubmatch(bound)
	if match == nil {
		return nil, 0, fmt.Errorf("text_trees partition bound %q is no range of versions", bound)
	}
	to, err := strconv.Atoi(match[2])
	if err != nil {
		return nil, 0, fmt.Errorf("text_trees partition bound %q: %w", bound, err)
	}
	if match[1] == "MINVALUE" {
		return nil, to, nil
	}
	from, err := strconv.Atoi(match[1])
	if err != nil {
		return nil, 0, fmt.Errorf("text_trees partition bound %q: %w", bound, err)
	}
	return &from, to, nil
}

// TextTreePartitions reads the partitions of text_trees and their bounds from the catalog, the
// legacy partition first and then by version. Before migration 20261217203931 text_trees has none.
func TextTreePartitions(ctx context.Context, q Queryer) ([]TextTreePartition, error) {
	rows, err := q.Query(ctx, `
		select c.relname::text, pg_get_expr(c.relpartbound, c.oid), i.inhdetachpending
		  from pg_inherits i join pg_class c on c.oid = i.inhrelid
		 where i.inhparent = 'public.text_trees'::regclass`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of text_trees: %w", err)
	}
	var partitions []TextTreePartition
	var bounds []string
	for rows.Next() {
		var p TextTreePartition
		var bound string
		if err := rows.Scan(&p.Name, &bound, &p.DetachPending); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the partitions of text_trees: %w", err)
		}
		partitions = append(partitions, p)
		bounds = append(bounds, bound)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the partitions of text_trees: %w", err)
	}
	for index, bound := range bounds {
		from, to, err := parseTextTreePartitionBound(bound)
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", partitions[index].Name, err)
		}
		partitions[index].From, partitions[index].To = from, to
	}
	slices.SortFunc(partitions, func(a, b TextTreePartition) int {
		switch {
		case a.From == nil && b.From == nil:
			return cmp.Compare(a.Name, b.Name)
		case a.From == nil:
			return -1
		case b.From == nil:
			return 1
		}
		return cmp.Compare(*a.From, *b.From)
	})
	return partitions, nil
}

// IsNoTextTreePartition reports whether err is Postgres refusing a row of text_trees that no
// partition covers (23514, "no partition of relation ... found for row"): a store at a version
// whose partition nobody has made, or one retention dropped since.
func IsNoTextTreePartition(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && strings.Contains(pgErr.Message, "no partition of relation")
}

// IsLockTimeout reports whether err is Postgres ending a lock wait at lock_timeout (55P03): an
// ensure held back by another ensure or by a retention's detach, which the boot tries again, or a
// guarded drop held back by a reader of its table, which retention skips.
func IsLockTimeout(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

// NewestTextTreeVersions is the two newest display-tree versions text_trees holds a row of, newest
// first, or fewer where it holds fewer. It reads them per attached partition, each through its copy
// of text_trees_by_version: the partition's newest version and its newest below that, one index
// entry each, so no partition's heap is read and a partition with no row gives no version. Two per
// partition, because the legacy partition can hold several versions, and the second newest
// version of the table may be its second.
func NewestTextTreeVersions(ctx context.Context, pool *Pool) ([]int, error) {
	partitions, err := TextTreePartitions(ctx, pool)
	if err != nil {
		return nil, err
	}
	statement := newestTextTreeVersionsQuery(partitions)
	if statement == "" {
		return nil, nil
	}
	rows, err := pool.Query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("read the newest versions of each partition of text_trees: %w", err)
	}
	var versions []int
	for rows.Next() {
		var newest, below *int
		if err := rows.Scan(&newest, &below); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the newest versions of each partition of text_trees: %w", err)
		}
		for _, version := range []*int{newest, below} {
			if version != nil {
				versions = append(versions, *version)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the newest versions of each partition of text_trees: %w", err)
	}
	slices.Sort(versions)
	versions = slices.Compact(versions)
	slices.Reverse(versions)
	return versions[:min(2, len(versions))], nil
}

// newestTextTreeVersionsQuery is NewestTextTreeVersions' statement over partitions: a row of each
// attached one, its newest version and its newest below that, or "" where none is attached.
func newestTextTreeVersionsQuery(partitions []TextTreePartition) string {
	reads := make([]string, 0, len(partitions))
	for _, p := range partitions {
		if p.DetachPending {
			continue
		}
		table := pgx.Identifier{"public", p.Name}.Sanitize()
		reads = append(reads, fmt.Sprintf(`select (select max(version) from %[1]s) as newest,
			(select max(version) from %[1]s where version < (select max(version) from %[1]s)) as below`, table))
	}
	return strings.Join(reads, "\nunion all\n")
}

// ensuredVersions is the set of display-tree versions one database is known to have a partition of
// text_trees for (Pool.textTreePartitions). A nil set holds nothing and records nothing.
type ensuredVersions struct {
	mu       sync.Mutex
	versions map[int]struct{}
}

func (e *ensuredVersions) holds(version int) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, held := e.versions[version]
	return held
}

func (e *ensuredVersions) add(version int) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.versions == nil {
		e.versions = map[int]struct{}{}
	}
	e.versions[version] = struct{}{}
}

func (e *ensuredVersions) forget(version int) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.versions, version)
}

// EnsureTextTreePartitionOnce is EnsureTextTreePartition for a version pool's set of ensured
// versions does not hold, and nothing for one it holds. The set is per database (the pool TextTrees
// wraps shares it), so a store makes one catalog read per database before its first store at a
// version, and none after.
func EnsureTextTreePartitionOnce(ctx context.Context, pool *Pool, version int) error {
	if pool.textTreePartitions.holds(version) {
		return nil
	}
	return EnsureTextTreePartition(ctx, pool, version)
}

// ForgetTextTreePartition drops version from pool's set of ensured versions, so the next
// EnsureTextTreePartitionOnce of it reads the catalog again: a store whose insert found no
// partition covering it (IsNoTextTreePartition), because retention dropped it since.
func ForgetTextTreePartition(pool *Pool, version int) {
	pool.textTreePartitions.forget(version)
}

// errTextTreeNameHeld rolls an ensure's transaction back when a standalone table holds the name of
// the partition it would make.
var errTextTreeNameHeld = errors.New("a standalone table holds the partition's name")

// EnsureTextTreePartition makes text_trees_v<version>, attached for version to version+1, unless an
// attached partition covers version already, and records version in pool's set of ensured versions.
// It refuses a version only a partition whose detach is pending covers, naming it: retention's
// FINALIZE of it comes first.
//
// It runs in one READ COMMITTED transaction, the pool's default (under REPEATABLE READ the catalog
// read would use a snapshot taken before the advisory lock's wait), under a lock_timeout of
// textTreeEnsureLockTimeout: it takes textTreePartitionLockKey, reads the partitions, and makes the
// table with `create table ... (like public.text_trees including all)` and attaches it, which takes
// SHARE UPDATE EXCLUSIVE on text_trees - no plain read or write conflicts with it - and ACCESS
// EXCLUSIVE on the new, empty table. CREATE TABLE ... PARTITION OF is not used: it takes ACCESS
// EXCLUSIVE on text_trees.
//
// A standalone table of the partition's name - retention detached it and its pass ended before the
// DROP, and a rollback needs the version again - holds rows that are a cache: the ensure rolls its
// transaction back, drops that table under the guard (guardedDropTextTreePartition) holding no
// connection meanwhile, and starts again.
func EnsureTextTreePartition(ctx context.Context, pool *Pool, version int) error {
	name := textTreePartitionName(version)
	for range 3 {
		err := ensureTextTreePartitionInTx(ctx, pool, version, name)
		if err == nil {
			pool.textTreePartitions.add(version)
			return nil
		}
		if !errors.Is(err, errTextTreeNameHeld) {
			return fmt.Errorf("make the partition of display tree version %d: %w", version, err)
		}
		if _, err := guardedDropTextTreePartition(ctx, pool, name); err != nil {
			return fmt.Errorf("make the partition of display tree version %d: drop the standalone table %s that holds its name: %w", version, name, err)
		}
	}
	return fmt.Errorf("make the partition of display tree version %d: a standalone table %s still holds its name after it was dropped twice", version, name)
}

// ensureTextTreePartitionInTx is one try of EnsureTextTreePartition: errTextTreeNameHeld where a
// standalone table holds name.
func ensureTextTreePartitionInTx(ctx context.Context, pool *Pool, version int, name string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = %d`, textTreeEnsureLockTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, textTreePartitionLockKey); err != nil {
			return fmt.Errorf("take the partition key: %w", err)
		}
		partitions, err := TextTreePartitions(ctx, tx)
		if err != nil {
			return err
		}
		pending := ""
		for _, p := range partitions {
			if !p.covers(version) {
				continue
			}
			if !p.DetachPending {
				return nil
			}
			pending = p.Name
		}
		if pending != "" {
			return fmt.Errorf("only %s covers it, and its detach is pending: retention's FINALIZE of it comes first", pending)
		}
		var held bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relname = $1)`, name).Scan(&held); err != nil {
			return fmt.Errorf("read whether %s exists: %w", name, err)
		}
		if held {
			return errTextTreeNameHeld
		}
		table := pgx.Identifier{"public", name}.Sanitize()
		if _, err := tx.Exec(ctx, `create table `+table+` (like public.text_trees including all)`); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`alter table public.text_trees attach partition %s for values from (%d) to (%d)`, table, version, version+1)); err != nil {
			return fmt.Errorf("attach %s: %w", name, err)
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
// behind it. It locks text_trees in no mode.
//
// It answers whether it dropped the table: false and no error where the table is attached, pending
// or not, or is gone already; false and the 55P03 error where the lock wait ended, which retention
// skips and an ensure answers.
func guardedDropTextTreePartition(ctx context.Context, pool *Pool, name string) (bool, error) {
	dropped := false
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
		if _, err := tx.Exec(ctx, `drop table `+table); err != nil {
			return err
		}
		dropped = true
		return nil
	})
	switch {
	case err == nil:
		return dropped, nil
	case errors.Is(err, errTextTreeAttached), isUndefinedTable(err):
		return false, nil
	default:
		return false, fmt.Errorf("drop %s: %w", name, err)
	}
}

// isUndefinedTable reports whether err is Postgres naming a relation that does not exist, or a
// table that is no partition of the relation a detach names (both 42P01).
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// detachTextTreePartition detaches the partition name concurrently (withDetachTimeout). A table that
// is no partition any more (42P01, "is not a partition of relation") was detached by someone else,
// and is no error: the pass goes on to the guarded drop.
func detachTextTreePartition(ctx context.Context, pool *Pool, name string) error {
	err := withDetachTimeout(ctx, pool, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` concurrently`)
	if err != nil && !isUndefinedTable(err) {
		return fmt.Errorf("detach %s: %w", name, err)
	}
	return nil
}

// finalizeTextTreePartition finishes the pending detach of the partition name (withDetachTimeout),
// and, as detachTextTreePartition, takes a table no longer a partition for one someone else
// finished.
func finalizeTextTreePartition(ctx context.Context, pool *Pool, name string) error {
	err := withDetachTimeout(ctx, pool, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` finalize`)
	if err != nil && !isUndefinedTable(err) {
		return fmt.Errorf("finish the detach of %s: %w", name, err)
	}
	return nil
}

// withDetachTimeout runs statement, a DETACH ... CONCURRENTLY or FINALIZE, under a statement_timeout
// of textTreeDetachTimeout. Both refuse to run in a transaction block, so the bound is a session SET:
// on one connection of pool it runs the SET, the statement and RESET as three statements, never one
// multi-statement string, which is an implicit transaction block. RESET gives back the pool's own
// bound, a startup parameter of its connections (TextTreeStatementTimeout); a connection whose RESET
// fails is closed rather than given back with the SET on it.
func withDetachTimeout(ctx context.Context, pool *Pool, statement string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set statement_timeout = %d`, textTreeDetachTimeout.Milliseconds())); err != nil {
		return err
	}
	_, runErr := conn.Exec(ctx, statement)
	resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(resetCtx, `reset statement_timeout`); err != nil {
		_ = conn.Conn().Close(resetCtx)
		return errors.Join(runErr, fmt.Errorf("reset the connection's statement_timeout: %w", err))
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
	type standalone struct {
		name    string
		version int
	}
	var below []standalone
	for _, name := range names {
		if name == "text_trees_legacy" {
			below = append(below, standalone{name: name, version: -1})
			continue
		}
		version, err := strconv.Atoi(strings.TrimPrefix(name, "text_trees_v"))
		if err == nil && version < bound {
			below = append(below, standalone{name: name, version: version})
		}
	}
	slices.SortFunc(below, func(a, b standalone) int { return cmp.Compare(a.version, b.version) })
	ordered := make([]string, 0, len(below))
	for _, s := range below {
		ordered = append(ordered, s.name)
	}
	return ordered, nil
}

// DropTextTreePartitionsBelow drops every partition of text_trees whose upper bound is at or below
// bound, reading none of their rows, and answers the tables it dropped and the ones it skipped
// because their guarded drop timed out on its lock, which the next pass tries again.
//
//   - First the standalone tables a pass that ended between a detach and its DROP left behind
//     (standaloneTextTreeTables): a committed detach takes a table out of pg_inherits at once, so
//     nothing else would ever drop it.
//   - Then a partition whose detach is pending, finished with FINALIZE and dropped: only one
//     partition can be pending at a time, so it goes before any other is detached.
//   - Then each attached partition whose upper bound is at or below bound, detached concurrently
//     and dropped.
//
// Every DROP is guarded (guardedDropTextTreePartition), and every detach and FINALIZE is bounded at
// textTreeDetachTimeout. A detach or FINALIZE that fails ends the pass with its error, the partition
// left pending for the next pass. Two passes do not run at once: retention runs inside the display
// tree fill's pass, under its lease.
func DropTextTreePartitionsBelow(ctx context.Context, pool *Pool, bound int) (dropped, skipped []string, err error) {
	drop := func(name string) error {
		gone, err := guardedDropTextTreePartition(ctx, pool, name)
		switch {
		case err == nil && gone:
			dropped = append(dropped, name)
		case IsLockTimeout(err):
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
		if err := finalizeTextTreePartition(ctx, pool, p.Name); err != nil {
			return dropped, skipped, err
		}
		if err := drop(p.Name); err != nil {
			return dropped, skipped, err
		}
	}
	for _, p := range partitions {
		if p.DetachPending || p.To > bound {
			continue
		}
		if err := detachTextTreePartition(ctx, pool, p.Name); err != nil {
			return dropped, skipped, err
		}
		if err := drop(p.Name); err != nil {
			return dropped, skipped, err
		}
	}
	return dropped, skipped, nil
}
