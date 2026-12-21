package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/pgclienttest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	blockSpansMigration     = 20261220163845
	blockSpansCopyMigration = 20261220163846
)

// mainBlockTextsUpsert is an earlier release's upsert of document_block_texts, which that release
// runs directly against the table.
const mainBlockTextsUpsert = `
	insert into document_block_texts (artifact_id, block_id, version, text)
	select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
	on conflict (artifact_id, block_id, version) do update set text = excluded.text`

// mainBlockTextRead is an earlier release's read of block $2 of document $1 as version $3 records
// it, the latest text at or before that version (main's refs.BlockTextAt), which that release runs
// directly against document_block_texts.
const mainBlockTextRead = `
	select text from document_block_texts where artifact_id = $1::uuid and block_id = $2 and version <= $3
	order by version desc limit 1`

// mainProcessRegisterInsert is an earlier release's registration insert into server_processes. It
// writes no server_process_block_spans row, so C1's explicit precondition query counts its row,
// live or not yet pruned, and C1's guard (document_block_spans_copy_every_process_registered)
// refuses C1 beside it. Once C1 has committed, nothing refuses the insert.
const mainProcessRegisterInsert = `
	insert into server_processes (instance, commit, dashboard_build, signing_keys,
		schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
		legion_state_intake)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	on conflict (instance) do update set heartbeat_at = now()`

const thisBuildProcessRegisterInsert = `
	with registered as (
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			legion_state_intake)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (instance) do update set heartbeat_at = now()
		returning instance
	)
	insert into server_process_block_spans (instance)
	select instance from registered
	on conflict (instance) do nothing`

// guardConstraint is C1's guard: the check on the copy's one row that refuses C1 while a
// server_processes row has no server_process_block_spans row, which C1 adds and drops again.
const guardConstraint = "document_block_spans_copy_every_process_registered"

// guardFunction is the function C1's guard calls, which C1 creates and drops again, as
// to_regprocedure names it.
const guardFunction = "block_texts_contract_unregistered_processes()"

func readBlockSpansTestdata(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return string(raw)
}

func seedBlockSpansDocument(t *testing.T, s *Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		values ('BSP', 'Block Spans', 'alice@d.example')
		on conflict (key) do nothing;
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('BSP-1', 'BSP', 1, 'Block Spans', '{"kind":"user","id":"alice"}', 'U')
		on conflict (key) do nothing;
	`); err != nil {
		t.Fatalf("seed project/issue: %v", err)
	}
	var artifactID string
	if err := s.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('BSP-1', 'BSP', $1, $1 || '.md', 'doc', $1 = 'spec', '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&artifactID); err != nil {
		t.Fatalf("seed document %s: %v", slug, err)
	}
	return artifactID
}

// blockTextsAsStored includes the table's file, every row's xmin and every column in key order.
// A table rewrite changes the file, and even an update that changes no value changes xmin.
func blockTextsAsStored(t *testing.T, s *Store) string {
	t.Helper()
	return readText(t, s, `
		select pg_relation_filenode('public.document_block_texts')::text || ' ' ||
		       coalesce(jsonb_agg(jsonb_build_array(b.xmin::text, to_jsonb(b))
		                         order by b.artifact_id, b.block_id, b.version), '[]'::jsonb)::text
		from document_block_texts b`)
}

func runContractCensus(t *testing.T, s *Store) int64 {
	t.Helper()
	query := readBlockSpansTestdata(t, "block_texts_contract_1_drained.census.sql")
	var count int64
	if err := s.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("run C1 census query: %v", err)
	}
	return count
}

func execSQLTx(ctx context.Context, s *Store, sql string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, sql); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func requireConstraintError(t *testing.T, err error, wantConstraint string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected constraint error %q, got nil", wantConstraint)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != wantConstraint {
		t.Fatalf("error = %v (constraint=%q), want constraint %q", err, func() string {
			if pgErr != nil {
				return pgErr.ConstraintName
			}
			return ""
		}(), wantConstraint)
	}
}

// requireC1LeftNoGuard fails t where s's catalog still holds C1's guard once C1 has committed: its
// check, guardConstraint, or its function, guardFunction, both of which C1 drops again in the same
// migration, so that nothing C1 leaves reads another table.
func requireC1LeftNoGuard(t *testing.T, s *Store) {
	t.Helper()
	var constraint, function bool
	if err := s.Pool.QueryRow(context.Background(), `
		select exists (select from pg_constraint where conname = $1),
		       to_regprocedure($2) is not null
	`, guardConstraint, guardFunction).Scan(&constraint, &function); err != nil {
		t.Fatalf("read whether C1's guard remains: %v", err)
	}
	if constraint {
		t.Errorf("the check %s is still there after C1 committed", guardConstraint)
	}
	if function {
		t.Errorf("the function %s is still there after C1 committed", guardFunction)
	}
}

// requireContractDropped fails t for each object C2 drops that s's catalog still holds after C2,
// document_block_texts, owe_block_texts_copy(), document_block_spans_owed and
// document_block_spans_copy, and for C1's guard function, which C1 dropped again.
func requireContractDropped(t *testing.T, s *Store) {
	t.Helper()
	var texts, owe, owed, copyRow, guard bool
	if err := s.Pool.QueryRow(context.Background(), `
		select to_regclass('public.document_block_texts') is not null,
		       to_regprocedure('public.owe_block_texts_copy()') is not null,
		       to_regclass('public.document_block_spans_owed') is not null,
		       to_regclass('public.document_block_spans_copy') is not null,
		       to_regprocedure($1) is not null
	`, guardFunction).Scan(&texts, &owe, &owed, &copyRow, &guard); err != nil {
		t.Fatalf("read whether what the contract drops remains: %v", err)
	}
	for _, object := range []struct {
		name    string
		remains bool
	}{
		{"document_block_texts", texts},
		{"owe_block_texts_copy()", owe},
		{"document_block_spans_owed", owed},
		{"document_block_spans_copy", copyRow},
		{guardFunction, guard},
	} {
		if object.remains {
			t.Errorf("%s is still there after C2", object.name)
		}
	}
}

// registryRows is what a restore of a dump taken between C1 and C2 must hold of the dumped
// database: the copy's one row, each server_processes row and each server_process_block_spans
// row, each table's rows as one JSON array in key order.
type registryRows struct {
	copyRow, processes, registrations string
}

func readRegistryRows(t *testing.T, s *Store) registryRows {
	t.Helper()
	var rows registryRows
	if err := s.Pool.QueryRow(context.Background(), `
		select (select coalesce(jsonb_agg(to_jsonb(c)), '[]') from document_block_spans_copy c)::text,
		       (select coalesce(jsonb_agg(to_jsonb(p) order by p.instance), '[]') from server_processes p)::text,
		       (select coalesce(jsonb_agg(to_jsonb(b) order by b.instance), '[]') from server_process_block_spans b)::text
	`).Scan(&rows.copyRow, &rows.processes, &rows.registrations); err != nil {
		t.Fatalf("read the copy's row and the process registry: %v", err)
	}
	return rows
}

// Migrations 20261220163845 (A) and 20261220163846 (B) run through the boot's runner
// (Store.migrate, applyMigrationOnce), and the contract migrations C1 and C2 through its
// pgmigrate.Locking.Exec under its migration key, each in a transaction of its own, over a
// database whose document_block_texts holds rows. A version record the test refuses rolls back
// the migration it records whole, and B's leaves A committed; a statement that fails after C1's or
// C2's own rolls that migration back whole. document_block_texts keeps its file and each row's
// xmin and values through A, B and C1, which copy no row: the background copy fills
// document_block_spans before C1, and the history reads the same after C1 and after C2.
func TestBlockSpansMigrationsRunThroughTheCurrentRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, blockSpansMigration-1)
	doc := seedBlockSpansDocument(t, s, "spec")
	if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1,
		[]string{"b-outer", "b-inner"}, []string{"café naïve résumé", "naïve"}); err != nil {
		t.Fatalf("seed pre-existing block texts: %v", err)
	}
	oldTexts := blockTextsAsStored(t, s)
	requireOldTexts := func(when string) {
		t.Helper()
		if got := blockTextsAsStored(t, s); got != oldTexts {
			t.Fatalf("%s changed document_block_texts' file, row versions or values:\nbefore %s\nafter  %s", when, oldTexts, got)
		}
	}
	requireRelations := func(want bool, names ...string) {
		t.Helper()
		for _, name := range names {
			if exists := tableExists(t, s, "public."+name); exists != want {
				t.Fatalf("%s exists = %v, want %v", name, exists, want)
			}
		}
	}
	// A's triggers are its last statements; nothing before A puts a trigger of its own on the table.
	requireOwnTriggers := func(want int) {
		t.Helper()
		var got int
		if err := s.Pool.QueryRow(ctx, `
			select count(*) from pg_trigger
			where tgrelid = 'public.document_block_texts'::regclass and not tgisinternal
		`).Scan(&got); err != nil {
			t.Fatalf("count the triggers on document_block_texts: %v", err)
		}
		if got != want {
			t.Fatalf("document_block_texts holds %d triggers of its own, want %d", got, want)
		}
	}
	set := migrationsThrough(t, blockSpansCopyMigration)
	beforeVersion := schemaVersion(t, s)

	// Refuse only the version record, after A's SQL has run, without changing either file.
	const refuseVersion = "block_spans_version_record_control"
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`
		alter table schema_migrations add constraint %s check (version <> %d)
	`, refuseVersion, blockSpansMigration)); err != nil {
		t.Fatalf("refuse A's version record: %v", err)
	}
	requireConstraintError(t, s.migrate(ctx, set), refuseVersion)
	if got := schemaVersion(t, s); got != beforeVersion {
		t.Fatalf("after A failed, schema version = %d, want %d", got, beforeVersion)
	}
	requireRelations(false, "document_block_spans", "document_block_spans_held_in",
		"document_block_spans_owed", "document_block_history", "document_block_spans_copy", "server_process_block_spans")
	requireOwnTriggers(0)
	requireOldTexts("A's failed version insert")

	// A and B are pending in one run. B's failed record must undo B, not A.
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`
		alter table schema_migrations drop constraint %s;
		alter table schema_migrations add constraint %s check (version <> %d)
	`, refuseVersion, refuseVersion, blockSpansCopyMigration)); err != nil {
		t.Fatalf("refuse B's version record: %v", err)
	}
	requireConstraintError(t, s.migrate(ctx, set), refuseVersion)
	if got := schemaVersion(t, s); got != blockSpansMigration {
		t.Fatalf("after B failed, schema version = %d, want committed A (%d)", got, blockSpansMigration)
	}
	requireRelations(true, "document_block_spans", "document_block_spans_held_in",
		"document_block_spans_owed", "document_block_history")
	requireRelations(false, "document_block_spans_copy", "server_process_block_spans")
	requireOwnTriggers(2)
	requireOldTexts("committed A and B's failed version insert")
	aRecordQuery := fmt.Sprintf(`select to_jsonb(m)::text || ' ' || m.xmin::text
		from schema_migrations m where version = %d`, blockSpansMigration)
	aRecord := readText(t, s, aRecordQuery)

	if _, err := s.Pool.Exec(ctx, "alter table schema_migrations drop constraint "+refuseVersion); err != nil {
		t.Fatalf("allow B's version record: %v", err)
	}
	if err := s.migrate(ctx, set); err != nil {
		t.Fatalf("finish A and B through the current runner: %v", err)
	}
	if got := readText(t, s, aRecordQuery); got != aRecord {
		t.Fatalf("retrying after B failed changed A's committed version record:\nbefore %s\nafter  %s", aRecord, got)
	}
	for _, migration := range []struct {
		version int
		name    string
	}{
		{blockSpansMigration, "20261220163845_document_block_spans.up.sql"},
		{blockSpansCopyMigration, "20261220163846_document_block_spans_copy.up.sql"},
	} {
		var name, checksum, appliedChecksum string
		if err := s.Pool.QueryRow(ctx, `
			select name, checksum, applied_checksum from schema_migrations where version = $1
		`, migration.version).Scan(&name, &checksum, &appliedChecksum); err != nil {
			t.Fatalf("read migration %d's version record: %v", migration.version, err)
		}
		wantChecksum := pgmigrate.Checksum(set["migrations/"+migration.name].Data)
		if name != migration.name || checksum != wantChecksum || appliedChecksum != wantChecksum {
			t.Fatalf("migration %d recorded (%s, %s, %s), want (%s, %s, %s)",
				migration.version, name, checksum, appliedChecksum, migration.name, wantChecksum, wantChecksum)
		}
	}
	requireRelations(true, "document_block_spans_copy", "server_process_block_spans")
	requireOldTexts("committed B")
	var spans, owed int
	var sweeping bool
	var copiedAt, verifiedAt *time.Time
	if err := s.Pool.QueryRow(ctx, `
		select (select count(*) from document_block_spans),
		       (select count(*) from document_block_spans_owed),
		       sweeping, copied_at, verified_at from document_block_spans_copy
	`).Scan(&spans, &owed, &sweeping, &copiedAt, &verifiedAt); err != nil {
		t.Fatalf("read the state A and B left for the background copy: %v", err)
	}
	if spans != 0 || owed != 0 || !sweeping || copiedAt != nil || verifiedAt != nil {
		t.Fatalf("after A and B: spans=%d owed=%d sweeping=%v copied_at=%v verified_at=%v; want no copied rows and a pending sweep",
			spans, owed, sweeping, copiedAt, verifiedAt)
	}

	// The deployment applies this build's later migrations, and then this build's background pass
	// copies the old rows. Both contract transactions still run over the nonempty old table.
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("apply this build's later migrations: %v", err)
	}
	requireOldTexts("this build's later migrations")
	copyBlockTextsToTheEnd(t, s)
	requireOldTexts("the background copy")
	if _, err := s.Pool.Exec(ctx, thisBuildProcessRegisterInsert,
		"77777777-7777-4777-8777-777777777777", "c1", "b1", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
		t.Fatalf("register a process of this build: %v", err)
	}
	if got := runContractCensus(t, s); got != 0 {
		t.Fatalf("explicit contract precondition = %d, want 0 before C1", got)
	}
	wantHistory := readBlockHistory(t, s)
	if len(wantHistory) != 2 {
		t.Fatalf("history before C1 has %d rows, want both old rows", len(wantHistory))
	}
	// These are the definitions and constraints that C1 or C2 can change. The row snapshots
	// also require the dropped tables to exist again after a failed C2.
	const contractShape = `
		select jsonb_build_array(
			pg_get_viewdef('public.document_block_history'::regclass),
			pg_get_functiondef('public.write_legacy_block_texts(uuid,integer,text[],text[])'::regprocedure),
			pg_get_functiondef('public.owe_block_texts_copy()'::regprocedure),
			(select jsonb_agg(jsonb_build_array(conname, pg_get_constraintdef(oid)) order by conname)
			 from pg_constraint where conrelid in ('public.document_block_spans_owed'::regclass,
			                                      'public.document_block_spans_copy'::regclass)),
			to_regprocedure('public.block_texts_contract_unregistered_processes()')::text
		)::text`
	apply := func(m pgmigrate.Migration) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return s.locking.Exec(ctx, tx, m, s.Pool.Config().BeforeConnect)
		})
	}
	for _, contract := range []struct {
		name      string
		committed func()
	}{
		{"block_texts_contract_1_drained.sql", func() {
			requireC1LeftNoGuard(t, s)
			requireOldTexts("committed C1")
		}},
		{"block_texts_contract_2_drop.sql", func() { requireContractDropped(t, s) }},
	} {
		name := contract.name
		migration := pgmigrate.Migration{Name: name, SQL: readBlockSpansTestdata(t, name)}
		shape := readText(t, s, contractShape)
		rows := readRegistryRows(t, s)
		failed := migration
		failed.SQL += "\nselect 1 / 0;"
		if err := apply(failed); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("%s's final-statement control = %v, want division by zero after its SQL", name, err)
		}
		if got := readText(t, s, contractShape); got != shape {
			t.Fatalf("%s left changed definitions or constraints after rollback:\nbefore %s\nafter  %s", name, shape, got)
		}
		if got := readRegistryRows(t, s); got != rows {
			t.Fatalf("%s changed copy or registry rows after rollback: before %+v, after %+v", name, rows, got)
		}
		requireOldTexts(name + " rolled back")
		if got := runContractCensus(t, s); got != 0 {
			t.Fatalf("explicit contract precondition after %s rolled back = %d, want 0", name, got)
		}
		if err := apply(migration); err != nil {
			t.Fatalf("commit %s through Locking.Exec: %v", name, err)
		}
		contract.committed()
		if got := readBlockHistory(t, s); !equalHistoryRows(got, wantHistory) {
			t.Fatalf("history after %s = %+v, want %+v", name, got, wantHistory)
		}
	}
}

func TestAnOldBuildsWriteMarksItsDocumentForTheCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, blockSpansCopyMigration)

	docDirect := seedBlockSpansDocument(t, s, "direct")
	docRollback := seedBlockSpansDocument(t, s, "rollback")
	docViaFunc := seedBlockSpansDocument(t, s, "via-func")

	// Direct insert (as an earlier build writes) marks the document owed with generation 1.
	if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, docDirect, 1, []string{"b1"}, []string{"first text"}); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	var gen1 int64
	if err := s.Pool.QueryRow(ctx, `select generation from document_block_spans_owed where artifact_id = $1::uuid`, docDirect).Scan(&gen1); err != nil {
		t.Fatalf("read owed row after insert: %v", err)
	}
	if gen1 != 1 {
		t.Errorf("generation after insert = %d, want 1", gen1)
	}

	// Direct upsert hitting on conflict ... do update raises generation.
	if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, docDirect, 1, []string{"b1"}, []string{"updated text"}); err != nil {
		t.Fatalf("legacy on conflict update: %v", err)
	}
	var gen2 int64
	if err := s.Pool.QueryRow(ctx, `select generation from document_block_spans_owed where artifact_id = $1::uuid`, docDirect).Scan(&gen2); err != nil {
		t.Fatalf("read owed row after update: %v", err)
	}
	if gen2 <= gen1 {
		t.Errorf("generation after on conflict update = %d, want > %d", gen2, gen1)
	}

	// Deleting the owed row and updating an existing document_block_texts row marks it owed again.
	if _, err := s.Pool.Exec(ctx, `delete from document_block_spans_owed where artifact_id = $1::uuid`, docDirect); err != nil {
		t.Fatalf("clear owed row: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, docDirect, 1, []string{"b1"}, []string{"updated again"}); err != nil {
		t.Fatalf("legacy update after clear: %v", err)
	}
	var gen3 int64
	if err := s.Pool.QueryRow(ctx, `select generation from document_block_spans_owed where artifact_id = $1::uuid`, docDirect).Scan(&gen3); err != nil {
		t.Fatalf("read owed row after update on cleared doc: %v", err)
	}
	if gen3 != 1 {
		t.Errorf("generation after update on cleared doc = %d, want 1", gen3)
	}

	// A rolled-back transaction leaves no mark.
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rollback tx: %v", err)
	}
	if _, err := tx.Exec(ctx, mainBlockTextsUpsert, docRollback, 1, []string{"b1"}, []string{"rolled back"}); err != nil {
		t.Fatalf("legacy insert in rollback tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback tx: %v", err)
	}
	var rolledBackOwed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from document_block_spans_owed where artifact_id = $1::uuid)`, docRollback).Scan(&rolledBackOwed); err != nil {
		t.Fatalf("check rolled-back owed row: %v", err)
	}
	if rolledBackOwed {
		t.Error("rolled-back legacy write left an owed row")
	}

	// A write through write_legacy_block_texts writes the row, leaves no owed mark on an unmarked
	// document, and resets the transaction-local setting to '' before returning.
	tx2, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin write_legacy_block_texts tx: %v", err)
	}
	defer func() { _ = tx2.Rollback(context.Background()) }()
	if _, err := tx2.Exec(ctx, `select write_legacy_block_texts($1::uuid, $2, $3::text[], $4::text[])`,
		docViaFunc, 1, []string{"b1", "b2"}, []*string{new("hello"), nil}); err != nil {
		t.Fatalf("call write_legacy_block_texts: %v", err)
	}
	var settingAfter string
	if err := tx2.QueryRow(ctx, `select current_setting('dispatch.block_texts_written_with_spans', true)`).Scan(&settingAfter); err != nil {
		t.Fatalf("read setting after write_legacy_block_texts: %v", err)
	}
	if settingAfter != "" {
		t.Errorf("setting after write_legacy_block_texts = %q, want empty string", settingAfter)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit write_legacy_block_texts tx: %v", err)
	}
	var viaFuncOwed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from document_block_spans_owed where artifact_id = $1::uuid)`, docViaFunc).Scan(&viaFuncOwed); err != nil {
		t.Fatalf("check via-func owed row: %v", err)
	}
	if viaFuncOwed {
		t.Error("write_legacy_block_texts left an owed row on an unmarked document")
	}

	// Calling write_legacy_block_texts on an already-owed document raises its generation.
	if _, err := s.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, $2, $3::text[], $4::text[])`,
		docDirect, 2, []string{"b2"}, []string{"second version"}); err != nil {
		t.Fatalf("write_legacy_block_texts on owed doc: %v", err)
	}
	var gen4 int64
	if err := s.Pool.QueryRow(ctx, `select generation from document_block_spans_owed where artifact_id = $1::uuid`, docDirect).Scan(&gen4); err != nil {
		t.Fatalf("read generation after write_legacy_block_texts on owed doc: %v", err)
	}
	if gen4 != gen3+1 {
		t.Errorf("generation after write_legacy_block_texts on owed doc = %d, want %d", gen4, gen3+1)
	}
}

func TestTheContractCensusCountsWhatTheCopyOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cases := []struct {
		name  string
		setup func(t *testing.T, s *Store)
		want  int64
	}{
		{
			name: "non-empty document_block_texts, no owed document, no copy row",
			setup: func(t *testing.T, s *Store) {
				doc := seedBlockSpansDocument(t, s, "spec")
				if _, err := s.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, 1, array['b1'], array['body'])`, doc); err != nil {
					t.Fatalf("write block text: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, `delete from document_block_spans_copy`); err != nil {
					t.Fatalf("delete copy row: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "one owed document",
			setup: func(t *testing.T, s *Store) {
				doc := seedBlockSpansDocument(t, s, "spec")
				if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1, []string{"b1"}, []string{"body"}); err != nil {
					t.Fatalf("legacy write: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
					t.Fatalf("mark copy done: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "copy row with copied_at null",
			setup: func(t *testing.T, s *Store) {
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = true, copied_at = null, verified_at = now()`); err != nil {
					t.Fatalf("set copied_at null: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "copy row with verified_at null",
			setup: func(t *testing.T, s *Store) {
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = null`); err != nil {
					t.Fatalf("set verified_at null: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "server_processes row with no registration row and a fresh heartbeat",
			setup: func(t *testing.T, s *Store) {
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
					t.Fatalf("mark copy done: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, mainProcessRegisterInsert,
					"11111111-1111-4111-8111-111111111111", "c0", "b0", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
					t.Fatalf("insert legacy process: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "server_processes row with no registration row and a heartbeat older than LiveWindow",
			setup: func(t *testing.T, s *Store) {
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
					t.Fatalf("mark copy done: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, mainProcessRegisterInsert,
					"22222222-2222-4222-8222-222222222222", "c0", "b0", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
					t.Fatalf("insert legacy process: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = '22222222-2222-4222-8222-222222222222'`); err != nil {
					t.Fatalf("age heartbeat: %v", err)
				}
			},
			want: 1,
		},
		{
			name: "copy row done, no owed document, and only a process with its registration row",
			setup: func(t *testing.T, s *Store) {
				if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
					t.Fatalf("mark copy done: %v", err)
				}
				if _, err := s.Pool.Exec(ctx, thisBuildProcessRegisterInsert,
					"33333333-3333-4333-8333-333333333333", "c1", "b1", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
					t.Fatalf("insert new-build process: %v", err)
				}
			},
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openMigratedTestStore(t, blockSpansCopyMigration)
			tc.setup(t, s)
			if got := runContractCensus(t, s); got != tc.want {
				t.Errorf("contract census count = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTheContractAppliesToAFreshDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c1SQL := readBlockSpansTestdata(t, "block_texts_contract_1_drained.sql")
	c2SQL := readBlockSpansTestdata(t, "block_texts_contract_2_drop.sql")

	t.Run("empty database applies migrations and commits C1 and C2", func(t *testing.T) {
		t.Parallel()
		s := openEmptyTestStore(t)
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate empty database: %v", err)
		}
		var sweeping bool
		var copiedAt, verifiedAt *time.Time
		if err := s.Pool.QueryRow(ctx, `select sweeping, copied_at, verified_at from document_block_spans_copy`).Scan(&sweeping, &copiedAt, &verifiedAt); err != nil {
			t.Fatalf("read copy row: %v", err)
		}
		if sweeping || copiedAt == nil || verifiedAt == nil {
			t.Fatalf("copy row on fresh DB: sweeping=%v copied_at=%v verified_at=%v; want false, non-null, non-null", sweeping, copiedAt, verifiedAt)
		}
		if err := execSQLTx(ctx, s, c1SQL); err != nil {
			t.Fatalf("apply C1 on fresh DB: %v", err)
		}
		requireC1LeftNoGuard(t, s)
		if err := execSQLTx(ctx, s, c2SQL); err != nil {
			t.Fatalf("apply C2 on fresh DB: %v", err)
		}
	})

	t.Run("database holding document_block_texts before Migration B sets sweeping true, fails C1 until the copy ends, and then commits C1 and C2", func(t *testing.T) {
		t.Parallel()
		s := openMigratedTestStore(t, blockSpansMigration-1)
		doc := seedBlockSpansDocument(t, s, "spec")
		if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1, []string{"b1"}, []string{"pre-existing text"}); err != nil {
			t.Fatalf("seed pre-existing block text: %v", err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate through Migration B: %v", err)
		}
		var sweeping bool
		var copiedAt, verifiedAt *time.Time
		if err := s.Pool.QueryRow(ctx, `select sweeping, copied_at, verified_at from document_block_spans_copy`).Scan(&sweeping, &copiedAt, &verifiedAt); err != nil {
			t.Fatalf("read copy row: %v", err)
		}
		if !sweeping || copiedAt != nil || verifiedAt != nil {
			t.Fatalf("copy row on populated DB: sweeping=%v copied_at=%v verified_at=%v; want true, nil, nil", sweeping, copiedAt, verifiedAt)
		}
		err := execSQLTx(ctx, s, c1SQL)
		requireConstraintError(t, err, "document_block_spans_copy_done")
		copyBlockTextsToTheEnd(t, s)
		if err := execSQLTx(ctx, s, c1SQL); err != nil {
			t.Fatalf("apply C1 once the copy has ended: %v", err)
		}
		requireC1LeftNoGuard(t, s)
		if err := execSQLTx(ctx, s, c2SQL); err != nil {
			t.Fatalf("apply C2 once the copy has ended: %v", err)
		}
		var text string
		if err := s.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1 and block_id = 'b1' and version = 1`, doc).Scan(&text); err != nil || text != "pre-existing text" {
			t.Fatalf("after the contract migrations b1 reads %q (%v), want the pre-existing text", text, err)
		}
	})
}

// CopyBlockTextsToTheEnd runs the real tick of docs' block-index reconciliation on s, whose last
// arm copies document_block_texts into document_block_spans, until the copy owes nothing: no
// document owed and both of its sweeps ended. block_spans_copy_tick_test.go sets it: that file is
// an external test of this package, which may import docs, where this package's own tests may not,
// since docs imports store.
var CopyBlockTextsToTheEnd func(t *testing.T, s *Store)

// copyBlockTextsToTheEnd runs CopyBlockTextsToTheEnd on s, failing t where this test binary holds
// no copy arm.
func copyBlockTextsToTheEnd(t *testing.T, s *Store) {
	t.Helper()
	if CopyBlockTextsToTheEnd == nil {
		t.Fatal("no copy arm to run: block_spans_copy_tick_test.go, which sets CopyBlockTextsToTheEnd, is not in this test binary")
	}
	CopyBlockTextsToTheEnd(t, s)
}

func TestARemovedDocumentLeavesNothingOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c1SQL := readBlockSpansTestdata(t, "block_texts_contract_1_drained.sql")
	c2SQL := readBlockSpansTestdata(t, "block_texts_contract_2_drop.sql")

	// api imports store, so calling api's HTTP removal route from package store would be an import
	// cycle; both builds remove a document with `delete from artifacts where id = $1` (api's removal
	// route, removeArtifact in internal/dispatch/api/artifact_removal.go). Here we test both a
	// document with legacy rows alone and one that also carries held spans rows referencing a holder
	// in document_block_spans.
	cases := []struct {
		name      string
		withSpans bool
	}{
		{name: "main's removal statement on owed legacy rows", withSpans: false},
		{name: "main's removal statement on owed document with held spans", withSpans: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openMigratedTestStore(t, blockSpansCopyMigration)
			if _, err := s.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
				t.Fatalf("mark copy done: %v", err)
			}
			doc := seedBlockSpansDocument(t, s, "spec")
			if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1, []string{"b-outer", "b-inner"}, []string{"alpha beta", "beta"}); err != nil {
				t.Fatalf("legacy write: %v", err)
			}
			if tc.withSpans {
				if _, err := s.Pool.Exec(ctx, `
					insert into document_block_spans (artifact_id, block_id, version, text, held_in, start, length) values
						($1::uuid, 'b-outer', 1, 'alpha beta', null, null, null),
						($1::uuid, 'b-inner', 1, null, 'b-outer', 6, 4)
				`, doc); err != nil {
					t.Fatalf("seed spans: %v", err)
				}
			}
			if got := runContractCensus(t, s); got != 1 {
				t.Fatalf("census before removal = %d, want 1", got)
			}

			if _, err := s.Pool.Exec(ctx, `delete from artifacts where id = $1::uuid`, doc); err != nil {
				t.Fatalf("delete artifact: %v", err)
			}
			var owedCount int64
			if err := s.Pool.QueryRow(ctx, `select count(*) from document_block_spans_owed`).Scan(&owedCount); err != nil {
				t.Fatalf("count owed: %v", err)
			}
			if owedCount != 0 {
				t.Errorf("owed count after artifact removal = %d, want 0", owedCount)
			}
			if got := runContractCensus(t, s); got != 0 {
				t.Fatalf("census after removal = %d, want 0", got)
			}
			if err := execSQLTx(ctx, s, c1SQL); err != nil {
				t.Fatalf("apply C1 after removal: %v", err)
			}
			requireC1LeftNoGuard(t, s)
			if err := execSQLTx(ctx, s, c2SQL); err != nil {
				t.Fatalf("apply C2 after removal: %v", err)
			}
		})
	}
}

type blockHistoryRow struct {
	artifactID string
	blockID    string
	version    int
	present    bool
	text       *string
}

func readBlockHistory(t *testing.T, s *Store) []blockHistoryRow {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `
		select artifact_id::text, block_id, version, present, text
		from document_block_history
		order by artifact_id, block_id, version
	`)
	if err != nil {
		t.Fatalf("read document_block_history: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (blockHistoryRow, error) {
		var row blockHistoryRow
		return row, r.Scan(&row.artifactID, &row.blockID, &row.version, &row.present, &row.text)
	})
	if err != nil {
		t.Fatalf("scan document_block_history: %v", err)
	}
	return got
}

func equalHistoryRows(a, b []blockHistoryRow) bool {
	return slices.EqualFunc(a, b, func(x, y blockHistoryRow) bool {
		if x.artifactID != y.artifactID || x.blockID != y.blockID || x.version != y.version || x.present != y.present {
			return false
		}
		if (x.text == nil) != (y.text == nil) {
			return false
		}
		return x.text == nil || *x.text == *y.text
	})
}

func TestNoLegacyWriteFallsBetweenTheContractsCensusAndItsDrop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c1SQL := readBlockSpansTestdata(t, "block_texts_contract_1_drained.sql")
	c2SQL := readBlockSpansTestdata(t, "block_texts_contract_2_drop.sql")

	// States 1–3: legacy writes across C1 census, C1 commit, and C2 drop.
	sWrite := openMigratedTestStore(t, blockSpansCopyMigration)
	doc := seedBlockSpansDocument(t, sWrite, "spec")
	if _, err := sWrite.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
		t.Fatalf("mark copy done: %v", err)
	}

	t.Run("legacy write between census and C1 fails C1 and keeps document_block_texts", func(t *testing.T) {
		if got := runContractCensus(t, sWrite); got != 0 {
			t.Fatalf("initial census = %d, want 0", got)
		}
		if _, err := sWrite.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1,
			[]string{"b-outer", "b-inner", "b-del"},
			[]*string{new("café naïve résumé"), new("naïve"), nil}); err != nil {
			t.Fatalf("legacy write: %v", err)
		}
		err := execSQLTx(ctx, sWrite, c1SQL)
		requireConstraintError(t, err, "document_block_spans_owed_drained")

		// C2 does not run; the text is still in document_block_texts.
		var text string
		if err := sWrite.Pool.QueryRow(ctx, `select text from document_block_texts where artifact_id = $1::uuid and block_id = 'b-inner' and version = 1`, doc).Scan(&text); err != nil {
			t.Fatalf("read document_block_texts after failed C1: %v", err)
		}
		if text != "naïve" {
			t.Errorf("stored text = %q, want %q", text, "naïve")
		}
	})

	t.Run("owed row drained, C1 commits, legacy write fails and write_legacy_block_texts succeeds", func(t *testing.T) {
		// Copy rows into document_block_spans (using rune offsets over multibyte text: "café " is
		// 5 runes, "naïve" is 5 runes) and drain the owed row.
		if _, err := sWrite.Pool.Exec(ctx, `
			insert into document_block_spans (artifact_id, block_id, version, text, held_in, start, length) values
				($1::uuid, 'b-outer', 1, 'café naïve résumé', null, null, null),
				($1::uuid, 'b-inner', 1, null, 'b-outer', 5, 5),
				($1::uuid, 'b-del', 1, null, null, null, null)
		`, doc); err != nil {
			t.Fatalf("copy spans: %v", err)
		}
		if _, err := sWrite.Pool.Exec(ctx, `delete from document_block_spans_owed where artifact_id = $1::uuid`, doc); err != nil {
			t.Fatalf("drain owed: %v", err)
		}
		if err := execSQLTx(ctx, sWrite, c1SQL); err != nil {
			t.Fatalf("commit C1: %v", err)
		}
		requireC1LeftNoGuard(t, sWrite)
		// Main's statement fails with the drained constraint.
		_, err := sWrite.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 2, []string{"b-legacy"}, []string{"blocked"})
		requireConstraintError(t, err, "document_block_spans_owed_drained")

		// A write through write_legacy_block_texts succeeds (and keeps spans in sync).
		if _, err := sWrite.Pool.Exec(ctx, `insert into document_block_spans (artifact_id, block_id, version, text) values ($1::uuid, 'b-new', 2, 'after C1')`, doc); err != nil {
			t.Fatalf("insert span after C1: %v", err)
		}
		if _, err := sWrite.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, 2, array['b-new'], array['after C1'])`, doc); err != nil {
			t.Fatalf("write_legacy_block_texts after C1: %v", err)
		}
	})

	t.Run("C2 commits and document_block_history matches oracle", func(t *testing.T) {
		oracle := readBlockHistory(t, sWrite)
		if len(oracle) != 4 {
			t.Fatalf("oracle rows = %d, want 4", len(oracle))
		}
		if err := execSQLTx(ctx, sWrite, c2SQL); err != nil {
			t.Fatalf("commit C2: %v", err)
		}
		requireContractDropped(t, sWrite)
		// write_legacy_block_texts is now a no-op so this build's writer keeps committing.
		if _, err := sWrite.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, 3, array['b-noop'], array['noop'])`, doc); err != nil {
			t.Fatalf("write_legacy_block_texts after C2: %v", err)
		}
		after := readBlockHistory(t, sWrite)
		if !equalHistoryRows(after, oracle) {
			t.Errorf("history after C2 differs from oracle:\n  got:  %+v\n  want: %+v", after, oracle)
		}
	})

	// States 4–8: an earlier build's process across C1's census, C1's commit and C2's. C1's guard
	// refuses beside its row, live or not yet pruned, and C1 commits once the row is gone. Nothing
	// fences server_processes after C1, so an earlier build can still register in the window this
	// change accepts: after C1 its legacy write fails at the owed table's constraint, and after C2
	// its block-text read and write find no table.
	sProc := openMigratedTestStore(t, blockSpansCopyMigration)
	docProc := seedBlockSpansDocument(t, sProc, "spec")
	if _, err := sProc.Pool.Exec(ctx, `select write_legacy_block_texts($1::uuid, 1, array['b1'], array['still here'])`, docProc); err != nil {
		t.Fatalf("seed legacy block text: %v", err)
	}
	if _, err := sProc.Pool.Exec(ctx, `update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now()`); err != nil {
		t.Fatalf("mark copy done: %v", err)
	}
	const legacyProcID = "44444444-4444-4444-8444-444444444444"
	earlierBuildRegisters := func(t *testing.T, id string) error {
		t.Helper()
		_, err := sProc.Pool.Exec(ctx, mainProcessRegisterInsert, id, "c0", "b0", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1)
		return err
	}

	t.Run("earlier build process registers between census and C1, failing C1 at its guard and preserving document_block_texts", func(t *testing.T) {
		if got := runContractCensus(t, sProc); got != 0 {
			t.Fatalf("initial census = %d, want 0", got)
		}
		if err := earlierBuildRegisters(t, legacyProcID); err != nil {
			t.Fatalf("earlier build register: %v", err)
		}
		if got := runContractCensus(t, sProc); got != 1 {
			t.Fatalf("census with earlier build = %d, want 1", got)
		}
		err := execSQLTx(ctx, sProc, c1SQL)
		requireConstraintError(t, err, guardConstraint)

		var kept string
		if err := sProc.Pool.QueryRow(ctx, `select text from document_block_texts where artifact_id = $1::uuid and block_id = 'b1' and version = 1`, docProc).Scan(&kept); err != nil {
			t.Fatalf("read document_block_texts after failed C1: %v", err)
		}
		if kept != "still here" {
			t.Errorf("kept text = %q, want %q", kept, "still here")
		}
	})

	t.Run("the earlier build's row past the live window and not yet pruned still fails C1 at its guard", func(t *testing.T) {
		if _, err := sProc.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '5 minutes' where instance = $1::uuid`, legacyProcID); err != nil {
			t.Fatalf("age the earlier build's heartbeat: %v", err)
		}
		if got := runContractCensus(t, sProc); got != 1 {
			t.Fatalf("census with the earlier build's stale row = %d, want 1", got)
		}
		err := execSQLTx(ctx, sProc, c1SQL)
		requireConstraintError(t, err, guardConstraint)
	})

	t.Run("once the earlier build's row is gone, C1 commits beside a registered process of this build", func(t *testing.T) {
		if _, err := sProc.Pool.Exec(ctx, thisBuildProcessRegisterInsert,
			"66666666-6666-4666-8666-666666666666", "c1", "b1", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
			t.Fatalf("register a process of this build: %v", err)
		}
		if _, err := sProc.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, legacyProcID); err != nil {
			t.Fatalf("prune the earlier build's row: %v", err)
		}
		if got := runContractCensus(t, sProc); got != 0 {
			t.Fatalf("census once the earlier build's row is gone = %d, want 0", got)
		}
		if err := execSQLTx(ctx, sProc, c1SQL); err != nil {
			t.Fatalf("commit C1: %v", err)
		}
		requireC1LeftNoGuard(t, sProc)
	})

	t.Run("after C1 an earlier build registers, reads the old table's text, and its legacy write fails at the owed table's constraint", func(t *testing.T) {
		if err := earlierBuildRegisters(t, "55555555-5555-4555-8555-555555555555"); err != nil {
			t.Fatalf("an earlier build's registration after C1: %v, want it to succeed, since nothing fences server_processes", err)
		}
		t.Log("after C1: an earlier build's registration succeeds; nothing fences server_processes")
		var text string
		if err := sProc.Pool.QueryRow(ctx, mainBlockTextRead, docProc, "b1", 1).Scan(&text); err != nil || text != "still here" {
			t.Fatalf("after C1 the earlier build reads b1 at version 1 as %q (%v), want the old table's %q", text, err, "still here")
		}
		t.Logf("after C1: the earlier build's read of b1 at version 1 answers the old table's text %q", text)
		_, err := sProc.Pool.Exec(ctx, mainBlockTextsUpsert, docProc, 2, []string{"b-legacy"}, []string{"blocked"})
		requireConstraintError(t, err, "document_block_spans_owed_drained")
		t.Logf("after C1: the earlier build's write of document_block_texts fails: %v", err)
	})

	t.Run("C2 commits beside the earlier build's row, and after it an earlier build registers and its block-text read and write fail with undefined_table", func(t *testing.T) {
		if err := execSQLTx(ctx, sProc, c2SQL); err != nil {
			t.Fatalf("commit C2 beside the earlier build's row: %v, want it to commit, since the guard ran once, as C1 added it", err)
		}
		t.Log("C2 commits beside the earlier build's unregistered row: the guard ran once, as C1 added it, and C1 dropped it")
		requireContractDropped(t, sProc)
		if err := earlierBuildRegisters(t, "88888888-8888-4888-8888-888888888888"); err != nil {
			t.Fatalf("an earlier build's registration after C2: %v, want it to succeed", err)
		}
		t.Log("after C2: an earlier build's registration succeeds")
		var text string
		err := sProc.Pool.QueryRow(ctx, mainBlockTextRead, docProc, "b1", 1).Scan(&text)
		if !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			t.Fatalf("after C2 the earlier build's read of b1 answers %q (%v), want undefined_table (SQLSTATE 42P01)", text, err)
		}
		t.Logf("after C2: the earlier build's read of a block text fails: %v", err)
		_, err = sProc.Pool.Exec(ctx, mainBlockTextsUpsert, docProc, 2, []string{"b-legacy"}, []string{"gone"})
		if !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			t.Fatalf("after C2 the earlier build's write of a block text answers %v, want undefined_table (SQLSTATE 42P01)", err)
		}
		t.Logf("after C2: the earlier build's write of a block text fails: %v", err)
	})
}

// No migration of this change takes a lock on server_processes, which every page reads, above
// ACCESS SHARE. Migrations 20261220163845 and 20261220163846 and the contract migrations C1 and C2
// each run through the runner's Locking.Exec, its first lock (FirstLockTables) included, in a
// transaction of its own under the migration key, over a store migrated to just before the first.
// Before each commits, its backend's rows of pg_locks are read: it holds SHARE UPDATE EXCLUSIVE on
// each table FirstLockTables names for it, so the first lock ran; the two migrations and C2 hold no
// mode on server_processes but ACCESS SHARE, and C1 exactly ACCESS SHARE, which its guard's read
// takes and holds until C1 commits, so a read of pg_locks that matched no lock fails C1.
func TestNoBlockSpansMigrationLocksServerProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, blockSpansMigration-1)
	migration := func(version int) string {
		t.Helper()
		text, err := MigrationText(version)
		if err != nil {
			t.Fatalf("read migration %d: %v", version, err)
		}
		return text
	}
	// readsProcesses is whether the step reads server_processes, and so must hold exactly
	// AccessShareLock on it, where the others may hold none.
	steps := []struct {
		name, sql      string
		readsProcesses bool
	}{
		{fmt.Sprintf("migration %d", blockSpansMigration), migration(blockSpansMigration), false},
		{fmt.Sprintf("migration %d", blockSpansCopyMigration), migration(blockSpansCopyMigration), false},
		{"C1", readBlockSpansTestdata(t, "block_texts_contract_1_drained.sql"), true},
		{"C2", readBlockSpansTestdata(t, "block_texts_contract_2_drop.sql"), false},
	}
	for _, step := range steps {
		if err := s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			// The tables Exec's first lock takes, read as Exec reads them: on the pinned transaction,
			// before the migration's statements run.
			if err := s.locking.Pin(ctx, tx); err != nil {
				return err
			}
			firstLocks, err := pgmigrate.FirstLockTables(ctx, tx, step.sql)
			if err != nil {
				return err
			}
			if err := s.locking.Exec(ctx, tx, pgmigrate.Migration{Name: step.name, SQL: step.sql}, s.Pool.Config().BeforeConnect); err != nil {
				return err
			}
			for _, table := range firstLocks {
				var held bool
				if err := tx.QueryRow(ctx, `
					select exists (select from pg_locks
						where pid = pg_backend_pid() and locktype = 'relation' and relation = $1::oid
							and mode = 'ShareUpdateExclusiveLock' and granted)
				`, table.OID).Scan(&held); err != nil {
					t.Fatalf("read the first lock %s holds on %s: %v", step.name, table.Qualified, err)
				}
				if !held {
					t.Errorf("%s holds no ShareUpdateExclusiveLock on %s, which its first lock takes", step.name, table.Qualified)
				}
				t.Logf("%s took its first lock on %s", step.name, table.Qualified)
			}
			var modes []string
			if err := tx.QueryRow(ctx, `
				select coalesce(array_agg(l.mode order by l.mode), '{}')
				from pg_locks l
				where l.pid = pg_backend_pid() and l.locktype = 'relation'
					and l.relation = 'public.server_processes'::regclass
			`).Scan(&modes); err != nil {
				t.Fatalf("read the locks %s holds on server_processes: %v", step.name, err)
			}
			t.Logf("%s holds %v on server_processes before it commits", step.name, modes)
			if step.readsProcesses {
				if !slices.Equal(modes, []string{"AccessShareLock"}) {
					t.Errorf("%s holds %v on server_processes before it commits, want exactly [AccessShareLock], its guard's read",
						step.name, modes)
				}
			} else if above := slices.DeleteFunc(modes, func(mode string) bool { return mode == "AccessShareLock" }); len(above) > 0 {
				t.Errorf("%s holds %s on server_processes before it commits, want no mode but AccessShareLock",
					step.name, strings.Join(above, ", "))
			}
			return nil
		}); err != nil {
			t.Fatalf("apply and commit %s through Locking.Exec: %v", step.name, err)
		}
	}
}

// A dump taken between C1 and C2 restores with pg_restore --jobs=4, whose jobs load the tables'
// rows in no fixed order: C1 drops its guard again, so no check C1 leaves reads another table, and
// each of ten restores into a new empty database exits 0 and holds the copy's row and every row of
// server_processes and server_process_block_spans that the dumped database holds. It does so with
// a process of an earlier build registered after C1, whose server_processes row has no
// registration row, and with only a process of this build registered.
func TestADumpTakenBetweenC1AndC2RestoresInParallel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c1SQL := readBlockSpansTestdata(t, "block_texts_contract_1_drained.sql")
	const restores = 10

	for _, variant := range []struct {
		name         string
		earlierBuild bool
	}{
		{name: "with a process of an earlier build registered after C1", earlierBuild: true},
		{name: "with only a process of this build registered", earlierBuild: false},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			// The copy's tick reads the tables of every later migration too (the owner lock's
			// artifact_deletions, the block index's event cursor), so the store is migrated whole.
			s := openTestStore(t)
			doc := seedBlockSpansDocument(t, s, "spec")
			if _, err := s.Pool.Exec(ctx, mainBlockTextsUpsert, doc, 1, []string{"b-outer", "b-inner"}, []string{"alpha beta", "beta"}); err != nil {
				t.Fatalf("write block texts as an earlier build does: %v", err)
			}
			copyBlockTextsToTheEnd(t, s)
			if _, err := s.Pool.Exec(ctx, thisBuildProcessRegisterInsert,
				"99999999-9999-4999-8999-999999999999", "c1", "b1", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
				t.Fatalf("register a process of this build: %v", err)
			}
			if err := execSQLTx(ctx, s, c1SQL); err != nil {
				t.Fatalf("commit C1 once the copy has ended: %v", err)
			}
			requireC1LeftNoGuard(t, s)
			wantProcesses := 1
			if variant.earlierBuild {
				if _, err := s.Pool.Exec(ctx, mainProcessRegisterInsert,
					"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "c0", "b0", []string{"k0"}, 1, 1, "", false, OwnerLockProtocol, 1); err != nil {
					t.Fatalf("register a process of an earlier build after C1: %v", err)
				}
				wantProcesses = 2
			}
			var copies, processes, registrations int
			if err := s.Pool.QueryRow(ctx, `
				select (select count(*) from document_block_spans_copy),
				       (select count(*) from server_processes),
				       (select count(*) from server_process_block_spans)
			`).Scan(&copies, &processes, &registrations); err != nil {
				t.Fatalf("count the copy's row and the process registry: %v", err)
			}
			if copies != 1 || processes != wantProcesses || registrations != 1 {
				t.Fatalf("the dumped database holds %d copy rows, %d server_processes rows and %d server_process_block_spans rows, want 1, %d and 1",
					copies, processes, registrations, wantProcesses)
			}
			source := readRegistryRows(t, s)

			var serverVersionNum int
			if err := s.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&serverVersionNum); err != nil {
				t.Fatalf("read the server's version: %v", err)
			}
			clients := pgclienttest.Require(t, serverVersionNum)
			dump := filepath.Join(t.TempDir(), "between-c1-and-c2.dump")
			if out, err := exec.CommandContext(ctx, clients.Dump, "--format=custom", "--no-owner", "--no-privileges",
				"--file", dump, s.Pool.Config().ConnString()).CombinedOutput(); err != nil {
				t.Fatalf("%s of the database between C1 and C2: %v (%s)", clients.Dump, err, strings.TrimSpace(string(out)))
			}
			// The restores run one after another, each into a database its subtest drops as it
			// ends, so a variant holds one restored database and one restore's four jobs at a time.
			for i := range restores {
				t.Run(fmt.Sprintf("restore %d of %d", i+1, restores), func(t *testing.T) {
					restored := openEmptyTestStore(t)
					out, err := exec.CommandContext(ctx, clients.Restore, "--no-owner", "--no-privileges", "--no-comments", "--exit-on-error", "--jobs=4",
						"--dbname", restored.Pool.Config().ConnString(), dump).CombinedOutput()
					if err != nil {
						t.Fatalf("pg_restore --jobs=4 of the dump taken between C1 and C2: %v\n%s", err, strings.TrimSpace(string(out)))
					}
					if got := readRegistryRows(t, restored); got != source {
						t.Errorf("the restored database holds\n  %+v\nwant the dumped database's\n  %+v", got, source)
					}
				})
			}
		})
	}
}
