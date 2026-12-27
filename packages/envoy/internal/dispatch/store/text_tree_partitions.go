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

const TextTreePartitionLockKey int64 = 0x5454524550415254

const (
	// textTreeEnsureLockTimeout bounds each lock an ensure waits for: the advisory lock another
	// ensure holds, and SHARE UPDATE EXCLUSIVE on text_trees for its ATTACH, which a retention's
	// detach or FINALIZE in another process holds for at most textTreeDetachStatementTimeout. A
	// step-off boot and envoy-dispatch migrate try again after it (cmd/dispatch).
	textTreeEnsureLockTimeout = 500 * time.Millisecond
	// textTreeDetachStatementTimeout and textTreeDetachLockTimeout are the statement_timeout and the
	// lock_timeout of the retention's and the repairs' DETACH ... CONCURRENTLY and FINALIZE
	// (withDetachTimeouts); the repair's ATTACH of the table again takes the statement_timeout alone
	// and keeps textTreeEnsureLockTimeout (attachPendingTextTreePartitionAgain). Each holds SHARE
	// UPDATE EXCLUSIVE on text_trees while it waits - the first step behind an anti-wraparound
	// autovacuum of the partition, the last behind a transaction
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

var ErrTextTreePartitionRepairBusy = errors.New("another session holds the display tree partition key, repairing a pending partition or changing the partitions; try again")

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

const TextTreesRecoveryCommand = `psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261221081302_text_trees_partitioned.down.sql -f 20261221081301_text_trees_legacy_validate.down.sql -f 20261221081300_text_trees_legacy_check.down.sql -c "` + textTreesRollbackVersionsDelete + `"`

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
		protection, err := textTreePartitionProtectionSQL(ctx, tx, name)
		if err != nil {
			return fmt.Errorf("protect %s: %w", name, err)
		}
		batch := &pgx.Batch{}
		batch.Queue(`create table ` + pgx.Identifier{"public", name}.Sanitize() + ` (like public.text_trees including all)`)
		if protection != "" {
			batch.Queue("do $text_tree_protection$ begin execute " +
				"'" + strings.ReplaceAll(protection, "'", "''") + "'; end; $text_tree_protection$")
		}
		batch.Queue(attachTextTreePartitionSQL(name, version, version+1))
		results := tx.SendBatch(ctx, batch)
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("create %s: %w", name, err)
		}
		if protection != "" {
			if _, err := results.Exec(); err != nil {
				_ = results.Close()
				return fmt.Errorf("protect %s: %w", name, err)
			}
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

func textTreePartitionProtectionSQL(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	var owner string
	var active, application int
	var dumpSelect, readerSelect, policyPrivilege, readerExists bool
	root := &keyRelation{policies: map[string]keyPolicy{}}
	if err := tx.QueryRow(ctx, `select pg_catalog.pg_get_userbyid(c.relowner)::text,
		c.relrowsecurity, c.relforcerowsecurity,
		(select count(*)::int from pg_catalog.pg_policy where polrelid = c.oid and polname = any($1::text[])),
		(select count(*)::int from pg_catalog.pg_policy where polrelid = c.oid
			and polname in ('dispatch_row_security', 'dispatch_other_roles')),
		exists(select from pg_catalog.aclexplode(c.relacl) acl join pg_catalog.pg_roles r on r.oid = acl.grantee
			where r.rolname = $2 and acl.privilege_type = 'SELECT'),
		exists(select from pg_catalog.aclexplode(c.relacl) acl join pg_catalog.pg_roles r on r.oid = acl.grantee
			where r.rolname = $3 and acl.privilege_type = 'SELECT')
			or exists(select from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
				join pg_catalog.pg_roles r on r.oid = acl.grantee
				where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
					and r.rolname = $3 and acl.privilege_type = 'SELECT'),
		exists(select from pg_catalog.aclexplode(c.relacl) acl join pg_catalog.pg_roles r on r.oid = acl.grantee
			where r.rolname = $4)
			or exists(select from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
				join pg_catalog.pg_roles r on r.oid = acl.grantee
				where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and r.rolname = $4),
		exists(select from pg_catalog.pg_roles where rolname = $3)
		from pg_catalog.pg_class c where c.oid = 'public.text_trees'::regclass`,
		[]string{readLoginPolicy, readLoginPermit, readDumpPolicy}, readDumpRole, "dispatch_reader", readLimitedRole).
		Scan(&owner, &root.rowSecurity, &root.forceRowSecurity, &active, &application, &dumpSelect, &readerSelect, &policyPrivilege, &readerExists); err != nil {
		return "", fmt.Errorf("read text_trees reader activation: %w", err)
	}
	if active == 0 {
		if application == 0 {
			if root.rowSecurity || root.forceRowSecurity {
				return "", keyNotHeld("text_trees", "row level security is active without canonical application policies")
			}
			return "", nil
		}
		return textTreePartitionApplicationProtectionSQL(name, owner, root, application)
	}
	if active != 3 {
		return "", keyNotHeld("text_trees", "final reader policy set is incomplete")
	}
	if readerSelect || policyPrivilege || owner == readLimitedRole || owner == "dispatch_reader" || owner == readDumpRole {
		return "", keyNotHeld("text_trees", "reader or policy-only grants differ from the server-only contract")
	}
	want, err := expectedRowSecurityRelation("text_trees")
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "set local search_path = "+rowSecurityCatalogSearchPath); err != nil {
		return "", err
	}
	rows, err := tx.Query(ctx, `select polname::text, polcmd::text, polpermissive,
		array(select role_name from (
			select case when role_oid = 0 then 'public' else pg_catalog.pg_get_userbyid(role_oid)::text end as role_name
			from unnest(polroles) role_oid
		) roles order by role_name collate "C"),
		coalesce(pg_catalog.pg_get_expr(polqual, polrelid, false), ''),
		coalesce(pg_catalog.pg_get_expr(polwithcheck, polrelid, false), '')
		from pg_catalog.pg_policy where polrelid = 'public.text_trees'::regclass`)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var policyName string
		var policy keyPolicy
		if err := rows.Scan(&policyName, &policy.Command, &policy.Permissive, &policy.Roles, &policy.Using, &policy.Check); err != nil {
			rows.Close()
			return "", err
		}
		root.policies[policyName] = policy
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	if err := checkExpectedPolicies("text_trees", root, want); err != nil {
		return "", err
	}
	rows, err = tx.Query(ctx, `select a.attname::text, n.nspname::text, t.typname::text, a.atttypmod
		from pg_catalog.pg_attribute a join pg_catalog.pg_type t on t.oid = a.atttypid
		join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		where a.attrelid = 'public.text_trees'::regclass and a.attnum > 0 and not a.attisdropped order by a.attnum`)
	if err != nil {
		return "", err
	}
	var columns []string
	seen := make(map[string]bool, len(want.Columns))
	for rows.Next() {
		var column string
		var held rowSecurityExpectedColumn
		if err := rows.Scan(&column, &held.TypeSchema, &held.TypeName, &held.TypeModifier); err != nil {
			rows.Close()
			return "", err
		}
		expected, exists := want.Columns[column]
		if exists && held != expected {
			rows.Close()
			return "", keyNotHeld("text_trees", "column "+column+" differs from the generated catalog expectation")
		}
		columns = append(columns, pgx.Identifier{column}.Sanitize())
		seen[column] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	for column := range want.Columns {
		if !seen[column] {
			return "", keyNotHeld("text_trees", "required column "+column+" is absent")
		}
	}
	if len(columns) == 0 {
		return "", keyNotHeld("text_trees", "runtime projection is absent")
	}
	table, exists := RowSecurityClasses["text_trees"]
	if !exists || table.Class != RowSecurityServer || table.View || table.Unkeyed || table.PartitionOf != "" {
		return "", keyNotHeld("text_trees", "canonical server-only partition root is unavailable")
	}
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "text_trees")
	if err != nil {
		return "", err
	}
	if len(metadata.Policies) == 0 {
		return "", keyNotHeld("text_trees", "canonical application policies are absent")
	}
	classes := RowSecurityList{"text_trees": table}
	table.PartitionOf = "text_trees"
	classes[name] = table
	reader, err := readLoginSQL(classes, []string{name})
	if err != nil {
		return "", err
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s owner to %s;\n", relation, pgx.Identifier{owner}.Sanitize())
	sql.WriteString(reader)
	for _, policy := range metadata.Policies {
		if policy.Command != "ALL" || len(policy.Roles) == 0 {
			return "", keyNotHeld("text_trees", "canonical application policy command or roles are unsupported")
		}
		roles := make([]string, len(policy.Roles))
		for i, role := range policy.Roles {
			roles[i] = pgx.Identifier{role}.Sanitize()
			if role == "public" {
				roles[i] = "public"
			}
		}
		kind := "restrictive"
		if policy.Permissive {
			kind = "permissive"
		}
		fmt.Fprintf(&sql, "create policy %s on %s as %s for all to %s",
			pgx.Identifier{policy.Name}.Sanitize(), relation, kind, strings.Join(roles, ", "))
		if policy.Using != "" {
			fmt.Fprintf(&sql, " using (%s)", policy.Using)
		}
		if policy.WithCheck != "" {
			fmt.Fprintf(&sql, " with check (%s)", policy.WithCheck)
		}
		sql.WriteString(";\n")
	}
	force := "no force"
	if want.ForceRowSecurity {
		force = "force"
	}
	fmt.Fprintf(&sql, "alter table only %s %s row level security;\n", relation, force)
	roles := "public, " + readDumpRole + ", " + readLimitedRole
	if readerExists {
		roles += ", dispatch_reader"
	}
	fmt.Fprintf(&sql, "revoke all privileges on table %s from %s;\n", relation, roles)
	fmt.Fprintf(&sql, "revoke all privileges (%s) on table %s from %s;\n", strings.Join(columns, ", "), relation, roles)
	fmt.Fprintf(&sql, "revoke select, insert, update, delete on table %s from %s;\n", relation, RequestRole)
	if dumpSelect {
		fmt.Fprintf(&sql, "grant select on table %s to %s;\n", relation, readDumpRole)
	}
	return sql.String(), nil
}

func textTreePartitionApplicationProtectionSQL(name, owner string, root *keyRelation, installed int) (string, error) {
	table, exists := RowSecurityClasses["text_trees"]
	if !exists || table.Class != RowSecurityServer || table.View || table.Unkeyed || table.PartitionOf != "" {
		return "", keyNotHeld("text_trees", "canonical server-only partition root is unavailable")
	}
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "text_trees")
	if err != nil {
		return "", err
	}
	if len(metadata.Policies) == 0 || installed != len(metadata.Policies) {
		return "", keyNotHeld("text_trees", "canonical application policy set is incomplete")
	}
	if !root.rowSecurity || root.forceRowSecurity {
		return "", keyNotHeld("text_trees", "application row level security flags differ from the server-only contract")
	}
	relation := pgx.Identifier{"public", name}
	application, err := rowSecurityPoliciesSQL(relation, metadata.Policies)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s owner to %s;\n", relation.Sanitize(), pgx.Identifier{owner}.Sanitize())
	sql.WriteString(application)
	fmt.Fprintf(&sql, "revoke select, insert, update, delete on table %s from %s;\n", relation.Sanitize(), RequestRole)
	fmt.Fprintf(&sql, `do $text_tree_application$ begin
		if (select count(*) from pg_catalog.pg_policy where polrelid = 'public.text_trees'::regclass) <> %d
			or exists(select from pg_catalog.pg_policy parent
				left join pg_catalog.pg_policy child on child.polrelid = %s::regclass and child.polname = parent.polname
				where parent.polrelid = 'public.text_trees'::regclass and (child.oid is null
					or child.polcmd <> parent.polcmd or child.polpermissive <> parent.polpermissive
					or child.polroles <> parent.polroles
					or pg_catalog.pg_get_expr(child.polqual, child.polrelid, false)
						is distinct from pg_catalog.pg_get_expr(parent.polqual, parent.polrelid, false)
					or pg_catalog.pg_get_expr(child.polwithcheck, child.polrelid, false)
						is distinct from pg_catalog.pg_get_expr(parent.polwithcheck, parent.polrelid, false))) then
			raise exception 'text_trees application policies differ from the canonical server-only contract';
		end if;
	end; $text_tree_application$;
`, len(metadata.Policies), "'"+strings.ReplaceAll(relation.Sanitize(), "'", "''")+"'")
	return sql.String(), nil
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
			if _, err := tx.Exec(ctx, StatementTimeoutSetting(textTreeDetachStatementTimeout)); err != nil {
				return fmt.Errorf("bound the attach of %s: %w", p.Name, err)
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

// withDetachTimeouts runs statement, a DETACH ... CONCURRENTLY or FINALIZE, on conn under a
// statement_timeout of textTreeDetachStatementTimeout and a lock_timeout of
// textTreeDetachLockTimeout (their comment says why). Both refuse to run in a transaction block, so
// the bounds are session SETs: it runs the two SETs, the statement and the two RESETs as separate
// statements, never one multi-statement string, which is an implicit transaction block. RESET gives
// back the connection's own bounds: on the display tree pool its startup parameters
// (TextTreeStatementTimeout; no lock_timeout), and on the shared pool, where the boot repairs, the
// session's default, the role's (RoleStatementTimeout) on a session opened after the role-default
// migration; a connection whose RESET fails is closed rather than given back with a SET on it.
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
