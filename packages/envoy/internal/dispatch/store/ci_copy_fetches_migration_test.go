package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// copyFetchesVersion is the copy fetch record migration (20261230053842_ci_copy_fetches). Its
// predecessor is copyDeliveryVersion.
const copyFetchesVersion = 20261230053842

// copyFetchesColumns are the columns of ci_copy_fetches, each granted to the read role.
var copyFetchesColumns = []string{"stream_epoch", "stream_seq", "delivery_guid", "kind", "published_at", "fetched_at"}

// X-3 (design r8 §4.6): rows #14165′ stored keep their state across migration 20261230053842, and
// a fetched_not_applied run then releases the alarm whose anchor it proves, as a delivery proof
// does. At 20261230053829, under a lane activation, the store has an anchored age alarm at 6 (it
// ends at minute 60) with a covered metadata_prefix 6..8 and a delivery proof 6..8 (it ends at
// minute 80), so the alarm is released; and an anchored alarm at 26 (it ends at minute 40) with a
// covered operator_purge row 26..28, which holds. The hold reads minute 40. After the migration the
// hold is the same, every gap row and every work row is the same, no ci_ function changes, and
// ci_copy_fetches exists and is empty. Then a run 26..26 is stored as the copy lane's watch stores
// it (cievents.InsertCIGap: reason fetched_not_applied, measured, durable_proved) and counted:
// the alarm at 26 is released, and the hold reads NULL.
// Red at #14165′: MigrateThrough(20261230053842) fails, no such migration.
// Mutants: the migration alters a ci_event_gaps column or replaces a lane function (the rows or
// the definitions change; fails); it writes stored rows (the rows change; fails).
func TestTheCopyFetchesMigrationKeepsStoredRowsAndARunReleasesTheAlarmItProves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, copyDeliveryVersion)
	at := laneEvidenceAt
	activateLaneEvidenceCover(t, ctx, database)
	written := []int64{
		insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 6, last: 6, from: at(30), to: at(60), counted: new(at(60)),
			unmeasured: true, anchor: new(int64(6)), reason: "oldest_uncommitted"}),
		insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 6, last: 8, from: at(10), to: at(20), counted: new(at(20)),
			reason: "metadata_prefix"}),
		insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 26, last: 26, from: at(35), to: at(40), counted: new(at(40)),
			unmeasured: true, anchor: new(int64(26)), reason: "oldest_uncommitted"}),
		insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 26, last: 28, from: at(45), to: at(55), closed: new(at(55)),
			operator: true, reason: "operator_purge"}),
	}
	var proof int64
	if err := database.Pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at,
			counted_at, unmeasured, unapplied_from, operator_purge, reason, durable_proved)
		values (1, 6, 8, $1, $2, null, $2, false, null, false, 'retention_prefix', true) returning id`, at(65), at(80)).Scan(&proof); err != nil {
		t.Fatalf("store the delivery proof 6..8: %v", err)
	}
	written = append(written, proof)
	coverLaneEvidenceWork(t, ctx, database, 1, 6, 8)
	coverLaneEvidenceWork(t, ctx, database, 1, 26, 28)
	controlHeld := new(at(40))
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, controlHeld) {
		t.Fatalf("at %d the hold reads %s, want %s: the alarm at 6 is released by its proof and the alarm at 26 holds",
			copyDeliveryVersion, laneEvidenceHoldText(got), laneEvidenceHoldText(controlHeld))
	}
	rows := laneEvidenceGapRows(t, ctx, database)
	gaps := copyDeliveryGapState(t, ctx, database, written)
	work := copyDeliveryWorkState(t, ctx, database)
	functions := copyDeliveryLaneFunctions(t, ctx, database)
	if _, found := functions["ci_lane_gap_to()"]; !found {
		t.Fatalf("control: the function read finds %d ci_ functions and no ci_lane_gap_to(), so an unchanged read proves nothing", len(functions))
	}

	if err := database.MigrateThrough(ctx, copyFetchesVersion); err != nil {
		t.Fatalf("migrate through %d: %v", copyFetchesVersion, err)
	}
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, controlHeld) {
		t.Errorf("after the migration the hold reads %s, want %s", laneEvidenceHoldText(got), laneEvidenceHoldText(controlHeld))
	}
	if after := laneEvidenceGapRows(t, ctx, database); after != rows {
		t.Errorf("the migration changed stored gap rows:\nbefore %s\nafter  %s", rows, after)
	}
	if after := copyDeliveryGapState(t, ctx, database, written); after != gaps {
		t.Errorf("the migration changed the columns of stored gap rows:\nbefore %s\nafter  %s", gaps, after)
	}
	if after := copyDeliveryWorkState(t, ctx, database); after != work {
		t.Errorf("the migration changed stored work rows:\nbefore %s\nafter  %s", work, after)
	}
	if changed := copyDeliveryFunctionChanges(functions, copyDeliveryLaneFunctions(t, ctx, database)); len(changed) != 0 {
		t.Errorf("the migration changed the ci_ functions %v, want none", changed)
	}
	var fetches int
	if err := database.Pool.QueryRow(ctx, `select count(*) from ci_copy_fetches`).Scan(&fetches); err != nil || fetches != 0 {
		t.Errorf("after the migration ci_copy_fetches holds %d rows (%v), want an empty table", fetches, err)
	}

	execFixture(t, ctx, database, "store the run 26..26 as the copy lane's watch stores it, counted",
		`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, counted_at,
			unmeasured, unapplied_from, operator_purge, reason, durable_proved)
		values (1, 26, 26, $1, $1, null, $2, false, null, false, 'fetched_not_applied', true)`, at(36), at(85))
	if got := laneEvidenceHold(t, ctx, database); got != nil {
		t.Errorf("with the run 26..26 the hold reads %s, want NULL: the run proves the anchor at 26 and the work row 26..28 is covered",
			laneEvidenceHoldText(got))
	}
	if after := copyDeliveryGapState(t, ctx, database, written); after != gaps {
		t.Errorf("the gap rows stored before the run changed:\nbefore %s\nafter  %s", gaps, after)
	}
}

// The read role dispatch_reader, which exists on the test server, can read each column of
// ci_copy_fetches, as migration 20261230053842 grants when the role exists. A member of
// dispatch_reader selects them.
// Controls: dispatch_reader exists; a withheld credential column reads as not granted; and with
// select (fetched_at) revoked in a child transaction the same read fails with insufficient_privilege.
// Red at #14165′: the table does not exist. Mutants: the grant without a column (the probe reads it
// not granted, and the member's select fails); the role check inverted (no column is granted).
func TestTheReadRoleReadsTheCopyFetchColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMigratedTestStore(t, copyFetchesVersion)
	var exists bool
	if err := st.Pool.QueryRow(ctx, `select to_regrole('dispatch_reader') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("dispatch_reader does not exist on the test server, so the migration's grant was not exercised")
	}
	for _, column := range copyFetchesColumns {
		var granted bool
		if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.ci_copy_fetches', $1::text, 'SELECT')`,
			column).Scan(&granted); err != nil {
			t.Fatalf("read the grant of ci_copy_fetches.%s: %v", column, err)
		}
		if !granted {
			t.Errorf("dispatch_reader cannot select ci_copy_fetches.%s", column)
		}
	}
	var withheld bool
	if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.agent_tokens', 'token_hash', 'SELECT')`).Scan(&withheld); err != nil {
		t.Fatal(err)
	}
	if withheld {
		t.Error("control: the probe reads the withheld agent_tokens.token_hash as granted, so a grant it reads proves nothing")
	}
	execFixture(t, ctx, st, "insert a fetch row", `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
		values (1, 7, 'fetched-7', 'check_run', $1)`, laneEvidenceAt(9))
	const query = "select stream_epoch, stream_seq, delivery_guid, kind, published_at, fetched_at from public.ci_copy_fetches"
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	if err := readAs(t, tx, role, query); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", query, err)
	}
	child, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const revoke = "revoke select (fetched_at) on public.ci_copy_fetches from dispatch_reader"
	readerSQL(t, child, revoke)
	if err := readAs(t, child, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("control: after %s, %s as a member of dispatch_reader: %v, want permission denied", revoke, query, err)
	}
	if err := child.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// Migration 20261230053842 has no down file (POLL ruling F: no down migration). Control: the gap
// cover migration, which has one, reads as having it.
// Red at #14165′: no embedded migration carries the version. No mutant: a mutant cannot add a file.
func TestTheCopyFetchesMigrationHasNoDownFile(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	down := map[int]string{}
	for _, migration := range migrations {
		if migration.Version == copyFetchesVersion || migration.Version == gapCoverVersion {
			down[migration.Version] = migration.DownName
		}
	}
	name, found := down[copyFetchesVersion]
	if !found {
		t.Fatalf("no embedded migration carries version %d", copyFetchesVersion)
	}
	if want := "20261228151437_ci_lane_gap_cover.down.sql"; down[gapCoverVersion] != want {
		t.Fatalf("control: the gap cover migration reads down file %q, want %q", down[gapCoverVersion], want)
	}
	if name != "" {
		t.Errorf("migration %d has the down file %s, want none", copyFetchesVersion, name)
	}
}
