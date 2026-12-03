package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// heldRelations are the 28 relations that production's long reads hold below the migration
// runner's free-share cut (28.0% of samples), so no audited migration may take ACCESS EXCLUSIVE on
// any of them.
var heldRelations = []string{
	"graph_nodes",
	"artifacts",
	"comments",
	"messages",
	"message_blocks",
	"asks",
	"document_blocks",
	"issues",
	"artifact_versions",
	"graph_tuples",
	"document_block_texts",
	"ask_block_texts",
	"comment_block_texts",
	"projects",
	"document_search",
	"embeddings",
	"refs",
	"block_refs",
	"ask_block_refs",
	"comment_block_refs",
	"message_block_refs",
	"comment_blocks",
	"ask_blocks",
	"events",
	"issue_components",
	"issue_links",
	"components",
	"issue_component_members",
}

// admittedView is not in heldRelations: long reads leave the view free (a sample of 3,000 on
// 2026-12-03 found it free in 66.5% of samples, with gaps up to 9.2 s), so `create or replace
// view graph_edges` taking ACCESS EXCLUSIVE on it is admitted by name for the five restatements
// in expectedGraphEdgesRestatements below.
const admittedView = "graph_edges"

// expectedGraphEdgesRestatements are the exact five audited migrations admitted to take a granted
// ACCESS EXCLUSIVE lock on admittedView.
var expectedGraphEdgesRestatements = []string{
	"20261126045001_graph_edges_message_tuples.up.sql",
	"20261126045002_graph_edges_comment_tuples.up.sql",
	"20261126045003_graph_edges_item_block_tuples.up.sql",
	"20261126045004_graph_edges_identity_mentions.up.sql",
	"20261126045005_graph_edges_identity_and_tuple_arm_filter.up.sql",
}

// olderMigrationsPath holds the frozen list of `<sha256>  <name>` entries for the forward
// migrations the base already ships. Every embedded migration not listed there with a matching
// SHA-256 digest is audited under the held-table reader, so any migration added or edited over the
// base is audited by default without updating a list.
const olderMigrationsPath = "testdata/one_inbox_older_migrations.txt"

// readOlderMigrations reads the frozen base migration digests from olderMigrationsPath, keyed by
// file name, failing on missing files, malformed lines, empty lists or duplicate entries.
func readOlderMigrations(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(olderMigrationsPath)
	if err != nil {
		t.Fatalf("read %s: %v", olderMigrationsPath, err)
	}
	older := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 || len(fields[0]) != 64 {
			t.Errorf("%s has malformed entry %q (want `<sha256>  <name>`)", olderMigrationsPath, trimmed)
			continue
		}
		digest, name := strings.ToLower(fields[0]), fields[1]
		if _, dup := older[name]; dup {
			t.Errorf("%s lists %s more than once", olderMigrationsPath, name)
		}
		older[name] = digest
	}
	if len(older) == 0 {
		t.Fatalf("%s holds no migration digests", olderMigrationsPath)
	}
	return older
}

// migrationMatchesOlder reports whether migration m appears in older with the same SHA-256 digest
// (pgmigrate.Load computes m.Checksum as the lower-case hex SHA-256 of m.SQL).
func migrationMatchesOlder(m pgmigrate.Migration, older map[string]string) bool {
	want, ok := older[m.Name]
	return ok && m.Checksum == want
}

const (
	auditPollInterval   = 5 * time.Millisecond
	auditWaitTimeout    = 30 * time.Second
	auditCleanupTimeout = 5 * time.Second
)

// lockFinding records a forbidden lock observed on a migration's backend (either an ungranted
// lock waiting behind the reader, or a granted ACCESS EXCLUSIVE lock on a held relation).
type lockFinding struct {
	Migration string
	Relation  string
	Mode      string
	Granted   bool
}

func (f lockFinding) String() string {
	if !f.Granted {
		return fmt.Sprintf("%s: %s %s (granted=%v, waits behind a reader)", f.Migration, f.Relation, f.Mode, f.Granted)
	}
	return fmt.Sprintf("%s: %s %s (granted=%v, held relation took ACCESS EXCLUSIVE)", f.Migration, f.Relation, f.Mode, f.Granted)
}

// migrationLock is one relation-level pg_locks row for a migration backend.
type migrationLock struct {
	OID      uint32
	Relation string
	RelKind  string
	Mode     string
	Granted  bool
}

// migrationLockAudit is the outcome of auditing one migration under a reader holding ACCESS SHARE
// on every currently existing held relation.
type migrationLockAudit struct {
	Locks    []migrationLock
	Findings []lockFinding
}

// TestOneInboxMigrationsTakeNoAccessExclusiveOnHeldRelations applies the shipped migration set in
// version order on an empty database of its own, auditing every embedded migration not in
// testdata/one_inbox_older_migrations.txt while a separate reader transaction holds ACCESS SHARE
// on every existing relation in heldRelations. An observer connection polls pg_locks (granted or
// not) so an ACCESS EXCLUSIVE lock that queues behind the reader is caught and named rather than
// hidden by `l.granted` or a bare timeout. It also asserts that granted ACCESS EXCLUSIVE on
// admittedView (graph_edges) is held by exactly the five expected restatements and no other
// audited migration, and logs every lock at SHARE UPDATE EXCLUSIVE or above on pre-existing
// relations.
func TestOneInboxMigrationsTakeNoAccessExclusiveOnHeldRelations(t *testing.T) {
	t.Parallel()
	migrations := shippedMigrations(t)
	older := readOlderMigrations(t)
	audited := make(map[string]bool)
	for _, m := range migrations {
		if !migrationMatchesOlder(m, older) {
			audited[m.Name] = true
		}
	}

	t.Run("every older migration is embedded", func(t *testing.T) {
		embedded := make(map[string]bool, len(migrations))
		for _, m := range migrations {
			embedded[m.Name] = true
		}
		for name := range older {
			if !embedded[name] {
				t.Errorf("%s lists %s, which is not in the embedded migrations", olderMigrationsPath, name)
			}
		}
		if len(audited) == 0 {
			t.Errorf("every embedded migration matches %s; nothing would be audited", olderMigrationsPath)
		}
		for _, name := range expectedGraphEdgesRestatements {
			if !audited[name] {
				t.Errorf("expectedGraphEdgesRestatements lists %s, which must be an audited embedded migration", name)
			}
		}
		if slices.Contains(heldRelations, admittedView) {
			t.Errorf("heldRelations must not include admittedView %q", admittedView)
		}
	})
	if t.Failed() {
		return
	}

	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.prepareVersionTable(ctx, migrations); err != nil {
		t.Fatalf("prepare schema migrations table: %v", err)
	}

	connString := store.Pool.Config().ConnString()
	var findings []lockFinding
	var graphEdgesAccessExclusive []string

	for _, migration := range migrations {
		if !audited[migration.Name] {
			if err := store.applyMigration(ctx, migrations, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			continue
		}

		audit, err := auditMigrationLocksUnderReader(ctx, connString, migration, heldRelations, true)
		if err != nil {
			t.Fatalf("audit %s: %v", migration.Name, err)
		}
		if len(audit.Findings) > 0 {
			findings = append(findings, audit.Findings...)
			// The audit cancelled and rolled back the offending migration and released the reader;
			// apply it plainly now so the rest of the set still has its schema and can be audited.
			if err := store.applyMigration(ctx, migrations, migration); err != nil {
				t.Fatalf("apply %s after audit finding: %v", migration.Name, err)
			}
			continue
		}
		if err := pgmigrate.Record(ctx, store.Pool, versionTable, migration); err != nil {
			t.Fatalf("record %s: %v", migration.Name, err)
		}
		if len(audit.Locks) == 0 {
			t.Logf("lock %s: none above ROW EXCLUSIVE on an existing relation", migration.Name)
			continue
		}
		for _, lock := range audit.Locks {
			t.Logf("lock %s: %s %s", migration.Name, lock.Relation, lock.Mode)
			if lock.Relation == admittedView && lock.Mode == "AccessExclusiveLock" && lock.Granted {
				graphEdgesAccessExclusive = append(graphEdgesAccessExclusive, migration.Name)
			}
		}
	}

	if len(findings) > 0 {
		lines := make([]string, len(findings))
		for i, finding := range findings {
			lines[i] = "  " + finding.String()
		}
		t.Errorf("audited migrations took forbidden locks:\n%s", strings.Join(lines, "\n"))
	}

	slices.Sort(graphEdgesAccessExclusive)
	wantGraphEdges := slices.Clone(expectedGraphEdgesRestatements)
	slices.Sort(wantGraphEdges)
	if !slices.Equal(graphEdgesAccessExclusive, wantGraphEdges) {
		t.Errorf("audited migrations holding granted AccessExclusiveLock on %s = %v, want %v",
			admittedView, graphEdgesAccessExclusive, wantGraphEdges)
	}
}

// TestTheMigrationLockAuditNamesAnAccessExclusiveThatWaitsBehindAReader is the negative control
// for auditMigrationLocksUnderReader, exercising the exact same audit code path against two
// synthetic migrations on an isolated copy of the latest schema: an ALTER TABLE on a held table
// must be caught while waiting behind the reader with granted=false, and a CREATE TABLE with a
// foreign key to a held table must pass with no finding while reporting ShareRowExclusiveLock.
func TestTheMigrationLockAuditNamesAnAccessExclusiveThatWaitsBehindAReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	connString := store.Pool.Config().ConnString()

	t.Run("access exclusive on a held table waits behind a reader and is named", func(t *testing.T) {
		synthetic := pgmigrate.Migration{
			Name: "synthetic_alter_asks.up.sql",
			SQL:  "alter table asks add column audit_control text;",
		}
		audit, err := auditMigrationLocksUnderReader(ctx, connString, synthetic, heldRelations, false)
		if err != nil {
			t.Fatalf("audit synthetic alter table: %v", err)
		}
		var matched *lockFinding
		for i := range audit.Findings {
			f := &audit.Findings[i]
			if f.Relation == "asks" && f.Mode == "AccessExclusiveLock" && !f.Granted {
				matched = f
				break
			}
		}
		if matched == nil {
			t.Fatalf("findings = %+v, want a finding on asks with mode AccessExclusiveLock and granted=false", audit.Findings)
		}
		rendered := matched.String()
		if !strings.Contains(rendered, "asks") || !strings.Contains(rendered, "AccessExclusiveLock") || !strings.Contains(rendered, "waits behind a reader") {
			t.Fatalf("finding text = %q, want it to name asks, AccessExclusiveLock, and waits behind a reader", rendered)
		}
		var hasColumn bool
		if err := store.Pool.QueryRow(ctx, `
			select exists (
				select 1 from information_schema.columns
				where table_schema = 'public' and table_name = 'asks' and column_name = 'audit_control'
			)`).Scan(&hasColumn); err != nil {
			t.Fatalf("check asks.audit_control absence: %v", err)
		}
		if hasColumn {
			t.Fatalf("asks.audit_control exists after cancelled synthetic migration, want rolled back")
		}
	})

	t.Run("foreign key share row exclusive on a held table passes and is reported", func(t *testing.T) {
		synthetic := pgmigrate.Migration{
			Name: "synthetic_fk_asks.up.sql",
			SQL:  "create table audit_control_side (ask_id uuid primary key references asks (id));",
		}
		audit, err := auditMigrationLocksUnderReader(ctx, connString, synthetic, heldRelations, false)
		if err != nil {
			t.Fatalf("audit synthetic foreign key table: %v", err)
		}
		if len(audit.Findings) != 0 {
			t.Fatalf("findings = %+v, want none for SHARE ROW EXCLUSIVE against an ACCESS SHARE reader", audit.Findings)
		}
		foundAskLock := slices.ContainsFunc(audit.Locks, func(lock migrationLock) bool {
			return lock.Relation == "asks" && lock.Mode == "ShareRowExclusiveLock" && lock.Granted
		})
		if !foundAskLock {
			t.Fatalf("locks = %+v, want asks ShareRowExclusiveLock (granted=true)", audit.Locks)
		}
		var sideTable *string
		if err := store.Pool.QueryRow(ctx, `select to_regclass('public.audit_control_side')::text`).Scan(&sideTable); err != nil {
			t.Fatalf("check audit_control_side absence: %v", err)
		}
		if sideTable != nil {
			t.Fatalf("audit_control_side exists (%q) after rolled-back synthetic migration, want absent", *sideTable)
		}
	})
}

// auditMigrationLocksUnderReader runs one migration against connString while a separate READER
// connection holds ACCESS SHARE on every currently existing relation in held, and a third
// OBSERVER connection polls pg_locks (granted or not) for the MIGRATOR backend.
//
// Any ungranted lock on a held relation (or any ungranted AccessExclusiveLock) is recorded as a
// finding, after which the migrator is cancelled via CancelRequest, drained, and rolled back.
// When Exec completes with no finding, all relation locks on pre-existing relations (relkind r,
// p, v, m) at SHARE UPDATE EXCLUSIVE or above are collected from pg_locks before the transactional
// migrator commits (when commit is true) or rolls back (when commit is false) and the reader
// releases its locks.
func auditMigrationLocksUnderReader(ctx context.Context, connString string, migration pgmigrate.Migration, held []string, commit bool) (migrationLockAudit, error) {
	var result migrationLockAudit

	observer, err := pgx.Connect(ctx, connString)
	if err != nil {
		return result, fmt.Errorf("connect observer: %w", err)
	}
	defer closeQuietly(observer)

	existedBefore, err := existingPublicRelations(ctx, observer)
	if err != nil {
		return result, fmt.Errorf("list relations before %s: %w", migration.Name, err)
	}
	existingHeld, err := existingHeldRelations(ctx, observer, held)
	if err != nil {
		return result, fmt.Errorf("list existing held relations before %s: %w", migration.Name, err)
	}
	heldSet := make(map[string]bool, len(held))
	for _, name := range held {
		heldSet[name] = true
	}

	reader, err := pgx.Connect(ctx, connString)
	if err != nil {
		return result, fmt.Errorf("connect reader: %w", err)
	}
	defer closeQuietly(reader)

	readerTx, err := reader.Begin(ctx)
	if err != nil {
		return result, fmt.Errorf("begin reader transaction: %w", err)
	}
	defer rollbackQuietly(readerTx)

	if err := lockRelationsAccessShare(ctx, readerTx, existingHeld); err != nil {
		return result, fmt.Errorf("reader lock held relations: %w", err)
	}

	migrator, err := pgx.Connect(ctx, connString)
	if err != nil {
		return result, fmt.Errorf("connect migrator: %w", err)
	}
	defer closeQuietly(migrator)

	var migratorPID int32
	if err := migrator.QueryRow(ctx, "select pg_backend_pid()").Scan(&migratorPID); err != nil {
		return result, fmt.Errorf("read migrator backend pid: %w", err)
	}

	var migratorTx pgx.Tx
	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()
	execDone := make(chan error, 1)

	type observedLockKey struct {
		oid  uint32
		mode string
	}
	observedGranted := map[observedLockKey]migrationLock{}
	if migration.NonTransactional {
		// A concurrent index build releases its ShareUpdateExclusiveLock before ExecNonTransactional
		// returns. Install a ddl_command_end trigger on the migrator connection to record each
		// created index's target table OID (as pgmigratetest.CheckTouchedTablesAgainstLocks does)
		// so the audit reports the real lock rather than claiming none.
		if _, err := migrator.Exec(ctx, `
			create temp table one_inbox_lock_audit_targets (relation oid);
			create function pg_temp.one_inbox_lock_audit_targets() returns event_trigger language plpgsql as $body$
			begin
				insert into one_inbox_lock_audit_targets
				select i.indrelid from pg_event_trigger_ddl_commands() d
				join pg_index i on i.indexrelid = d.objid where d.classid = 'pg_class'::regclass;
			end $body$;
			create event trigger one_inbox_lock_audit_targets on ddl_command_end when tag in ('CREATE INDEX')
			execute function pg_temp.one_inbox_lock_audit_targets()`); err != nil {
			return result, fmt.Errorf("install concurrent index audit for %s: %w", migration.Name, err)
		}
		defer func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), auditCleanupTimeout)
			defer cleanCancel()
			_, _ = migrator.Exec(cleanCtx, `
				drop event trigger if exists one_inbox_lock_audit_targets;
				drop function if exists pg_temp.one_inbox_lock_audit_targets();
				drop table if exists one_inbox_lock_audit_targets`)
		}()
		go func() {
			execDone <- pgmigrate.ExecNonTransactional(execCtx, migrator, migration, nil)
		}()
	} else {
		migratorTx, err = migrator.Begin(ctx)
		if err != nil {
			return result, fmt.Errorf("begin migrator transaction: %w", err)
		}
		defer rollbackQuietly(migratorTx)
		go func() {
			execDone <- pgmigrate.Exec(execCtx, migratorTx, migration, nil)
		}()
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, auditWaitTimeout)
	defer waitCancel()
	ticker := time.NewTicker(auditPollInterval)
	defer ticker.Stop()

	var execErr error
	cancelled := false
poll:
	for {
		select {
		case execErr = <-execDone:
			break poll
		case <-waitCtx.Done():
			diagCtx, diagCancel := context.WithTimeout(context.Background(), auditCleanupTimeout)
			locksDesc, lockErr := readAllBackendLocksSummary(diagCtx, observer, migratorPID)
			diagCancel()
			cancelAndDrainMigrator(migrator, execCancel, execDone)
			if lockErr != nil {
				return result, fmt.Errorf("timed out after %s waiting for %s (and reading pg_locks failed: %v)",
					auditWaitTimeout, migration.Name, lockErr)
			}
			return result, fmt.Errorf("timed out after %s waiting for %s; current pg_locks: %s",
				auditWaitTimeout, migration.Name, locksDesc)
		case <-ticker.C:
			rows, err := readBackendRelationLocks(waitCtx, observer, migratorPID)
			if err != nil {
				if waitCtx.Err() != nil {
					continue
				}
				cancelAndDrainMigrator(migrator, execCancel, execDone)
				return result, fmt.Errorf("observe pg_locks for %s: %w", migration.Name, err)
			}
			for _, row := range rows {
				if !row.Granted && (heldSet[row.Relation] || row.Mode == "AccessExclusiveLock") {
					result.Findings = append(result.Findings, lockFinding{
						Migration: migration.Name,
						Relation:  row.Relation,
						Mode:      row.Mode,
						Granted:   false,
					})
				} else if row.Granted && migration.NonTransactional {
					if _, existed := existedBefore[row.OID]; existed && lockModeRank(row.Mode) >= lockModeRank("ShareUpdateExclusiveLock") {
						observedGranted[observedLockKey{oid: row.OID, mode: row.Mode}] = row
					}
				}
			}
			if len(result.Findings) > 0 {
				cancelled = true
				cancelAndDrainMigrator(migrator, execCancel, execDone)
				break poll
			}
		}
	}

	if cancelled {
		rollbackQuietly(migratorTx)
		rollbackQuietly(readerTx)
		return result, nil
	}
	if execErr != nil {
		var timeoutErr *pgmigrate.LockTimeoutError
		if errors.As(execErr, &timeoutErr) && timeoutErr.Wait != nil && timeoutErr.Wait.Object != "" {
			result.Findings = append(result.Findings, lockFinding{
				Migration: migration.Name,
				Relation:  timeoutErr.Wait.Object,
				Mode:      timeoutErr.Wait.Mode,
				Granted:   false,
			})
			rollbackQuietly(migratorTx)
			rollbackQuietly(readerTx)
			return result, nil
		}
		return result, fmt.Errorf("execute %s: %w", migration.Name, execErr)
	}

	finalRows, err := readBackendRelationLocks(ctx, observer, migratorPID)
	if err != nil {
		return result, fmt.Errorf("read final pg_locks for %s: %w", migration.Name, err)
	}
	if migration.NonTransactional {
		for _, row := range observedGranted {
			finalRows = append(finalRows, row)
		}
		targetRows, err := migrator.Query(ctx, `select distinct relation from one_inbox_lock_audit_targets`)
		if err != nil {
			return result, fmt.Errorf("read concurrent index targets for %s: %w", migration.Name, err)
		}
		defer targetRows.Close()
		for targetRows.Next() {
			var oid uint32
			if err := targetRows.Scan(&oid); err != nil {
				return result, fmt.Errorf("scan concurrent index target for %s: %w", migration.Name, err)
			}
			if name, existed := existedBefore[oid]; existed {
				finalRows = append(finalRows, migrationLock{
					OID:      oid,
					Relation: name,
					Mode:     "ShareUpdateExclusiveLock",
					Granted:  true,
				})
			}
		}
		if err := targetRows.Err(); err != nil {
			return result, fmt.Errorf("read concurrent index targets for %s: %w", migration.Name, err)
		}
	}
	result.Locks = filterExistingLocksAboveRowExclusive(finalRows, existedBefore)
	for _, lock := range result.Locks {
		if heldSet[lock.Relation] && lock.Mode == "AccessExclusiveLock" {
			result.Findings = append(result.Findings, lockFinding{
				Migration: migration.Name,
				Relation:  lock.Relation,
				Mode:      lock.Mode,
				Granted:   lock.Granted,
			})
		}
	}

	if migratorTx != nil {
		if commit && len(result.Findings) == 0 {
			if err := migratorTx.Commit(ctx); err != nil {
				return result, fmt.Errorf("commit %s: %w", migration.Name, err)
			}
		} else {
			if err := migratorTx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				return result, fmt.Errorf("rollback %s: %w", migration.Name, err)
			}
		}
	}
	if err := readerTx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		return result, fmt.Errorf("release reader after %s: %w", migration.Name, err)
	}
	return result, nil
}

// existingPublicRelations returns every table, partitioned table, view, and materialized view
// currently in the public schema, keyed by pg_class.oid.
func existingPublicRelations(ctx context.Context, conn *pgx.Conn) (map[uint32]string, error) {
	rows, err := conn.Query(ctx, `
		select c.oid, c.relname::text
		from pg_class c
		where c.relnamespace = 'public'::regnamespace
		  and c.relkind in ('r', 'p', 'v', 'm')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	relations := map[uint32]string{}
	for rows.Next() {
		var oid uint32
		var name string
		if err := rows.Scan(&oid, &name); err != nil {
			return nil, err
		}
		relations[oid] = name
	}
	return relations, rows.Err()
}

// existingHeldRelations returns the subset of held that currently exist in public (via to_regclass).
func existingHeldRelations(ctx context.Context, conn *pgx.Conn, held []string) ([]string, error) {
	rows, err := conn.Query(ctx, `
		select name
		from unnest($1::text[]) as name
		where to_regclass('public.' || quote_ident(name)) is not null`, held)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var existing []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		existing = append(existing, name)
	}
	return existing, rows.Err()
}

// lockRelationsAccessShare acquires ACCESS SHARE on every relation in relations in one statement.
func lockRelationsAccessShare(ctx context.Context, tx pgx.Tx, relations []string) error {
	if len(relations) == 0 {
		return nil
	}
	quoted := make([]string, len(relations))
	for i, name := range relations {
		quoted[i] = pgx.Identifier{"public", name}.Sanitize()
	}
	_, err := tx.Exec(ctx, "lock table "+strings.Join(quoted, ", ")+" in access share mode")
	return err
}

// readBackendRelationLocks reads every relation lock of backend pid in public, granted or not.
func readBackendRelationLocks(ctx context.Context, conn *pgx.Conn, pid int32) ([]migrationLock, error) {
	rows, err := conn.Query(ctx, `
		select c.oid, c.relname::text, c.relkind::text, l.mode, l.granted
		from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1
		  and l.locktype = 'relation'
		  and c.relnamespace = 'public'::regnamespace`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var locks []migrationLock
	for rows.Next() {
		var lock migrationLock
		if err := rows.Scan(&lock.OID, &lock.Relation, &lock.RelKind, &lock.Mode, &lock.Granted); err != nil {
			return nil, err
		}
		locks = append(locks, lock)
	}
	return locks, rows.Err()
}

// readAllBackendLocksSummary reads every pg_locks row (relation, virtualxid, transactionid, etc.)
// for backend pid, used only to diagnose a 30 s wait timeout.
func readAllBackendLocksSummary(ctx context.Context, conn *pgx.Conn, pid int32) (string, error) {
	rows, err := conn.Query(ctx, `
		select l.locktype, coalesce(c.relname::text, ''), l.mode, l.granted
		from pg_locks l
		left join pg_class c on c.oid = l.relation
		where l.pid = $1
		order by l.granted, l.locktype, 2, l.mode`, pid)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var locktype, relname, mode string
		var granted bool
		if err := rows.Scan(&locktype, &relname, &mode, &granted); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s/%s %s granted=%v", locktype, relname, mode, granted))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(parts) == 0 {
		return "none", nil
	}
	return strings.Join(parts, ", "), nil
}

// cancelAndDrainMigrator requests Postgres to cancel the migrator's active statement and waits
// for the migrator goroutine to exit, falling back to cancelling its context if the out-of-band
// cancel does not unblock it within auditCleanupTimeout.
func cancelAndDrainMigrator(migrator *pgx.Conn, execCancel context.CancelFunc, execDone <-chan error) {
	cancelCtx, cancel := context.WithTimeout(context.Background(), auditCleanupTimeout)
	defer cancel()
	_ = migrator.PgConn().CancelRequest(cancelCtx)
	timer := time.NewTimer(auditCleanupTimeout)
	defer timer.Stop()
	select {
	case <-execDone:
		return
	case <-timer.C:
		execCancel()
		<-execDone
	}
}

// filterExistingLocksAboveRowExclusive keeps locks on relations that existed before the migration
// (relkind r, p, v, m) whose mode is SHARE UPDATE EXCLUSIVE or stronger, sorted and deduplicated.
func filterExistingLocksAboveRowExclusive(rows []migrationLock, existedBefore map[uint32]string) []migrationLock {
	var kept []migrationLock
	for _, row := range rows {
		preName, existed := existedBefore[row.OID]
		if !existed {
			continue
		}
		if lockModeRank(row.Mode) < lockModeRank("ShareUpdateExclusiveLock") {
			continue
		}
		row.Relation = preName
		kept = append(kept, row)
	}
	slices.SortFunc(kept, func(a, b migrationLock) int {
		if c := cmp.Compare(a.Relation, b.Relation); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Mode, b.Mode); c != 0 {
			return c
		}
		if a.Granted != b.Granted {
			if !a.Granted {
				return -1
			}
			return 1
		}
		return 0
	})
	return slices.CompactFunc(kept, func(a, b migrationLock) bool {
		return a.Relation == b.Relation && a.Mode == b.Mode && a.Granted == b.Granted
	})
}

// lockModeRank orders PostgreSQL's relation lock modes from weakest (AccessShareLock) to
// strongest (AccessExclusiveLock). An unknown mode ranks highest so it is never silently dropped.
func lockModeRank(mode string) int {
	switch mode {
	case "AccessShareLock":
		return 1
	case "RowShareLock":
		return 2
	case "RowExclusiveLock":
		return 3
	case "ShareUpdateExclusiveLock":
		return 4
	case "ShareLock":
		return 5
	case "ShareRowExclusiveLock":
		return 6
	case "ExclusiveLock":
		return 7
	case "AccessExclusiveLock":
		return 8
	default:
		return 99
	}
}

func rollbackQuietly(tx pgx.Tx) {
	if tx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), auditCleanupTimeout)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func closeQuietly(conn *pgx.Conn) {
	if conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), auditCleanupTimeout)
	defer cancel()
	_ = conn.Close(ctx)
}
