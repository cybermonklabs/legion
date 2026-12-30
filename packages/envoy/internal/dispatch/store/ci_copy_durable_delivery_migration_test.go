package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copyDeliveryVersion is the copy durable delivery migration (20261230053829_ci_copy_durable_delivery).
// Its predecessor is laneEvidenceVersion.
const copyDeliveryVersion = 20261230053829

// copyDeliveryColumns are the columns migration copyDeliveryVersion adds, by table, in the order it
// adds them.
var copyDeliveryColumns = []struct {
	table   string
	columns []string
}{
	{"ci_event_positions", []string{"delivered_seq", "delivered_consumer_seq", "delivered_at", "delivered_epoch", "delivered_consumer_created", "held_jumps"}},
	{"ci_loss_recovery", []string{"proved_after_raw", "proved_after_receipt", "proved_after_guid", "request_retained_through", "request_earliest_at",
		"request_receipt_covered_at", "request_receipt_covered_epoch", "request_receipt_window_incomplete"}},
}

// copyDeliveryColumnsPresent is each column of copyDeliveryColumns the schema has, as table.column.
func copyDeliveryColumnsPresent(t *testing.T, ctx context.Context, database *Store) []string {
	t.Helper()
	var present []string
	for _, table := range copyDeliveryColumns {
		var columns []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg($1::text || '.' || a.attname::text order by a.attnum), '{}')
			from pg_attribute a
			where a.attrelid = ('public.' || $1::text)::regclass and a.attnum > 0 and not a.attisdropped
				and a.attname::text = any($2::text[])`, table.table, table.columns).Scan(&columns); err != nil {
			t.Fatalf("read the columns of %s: %v", table.table, err)
		}
		present = append(present, columns...)
	}
	return present
}

// copyDeliveryGapState is every column of each ci_event_gaps row whose id is in ids, in id order.
func copyDeliveryGapState(t *testing.T, ctx context.Context, database *Store, ids []int64) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(to_jsonb(g)::text, '; ' order by g.id), '')
		from ci_event_gaps g where g.id = any($1::bigint[])`, ids).Scan(&rows); err != nil {
		t.Fatalf("read the gap rows %v: %v", ids, err)
	}
	return rows
}

// copyDeliveryWorkState is every ci_loss_recovery row with the columns the schema at
// laneEvidenceVersion has, in id order.
func copyDeliveryWorkState(t *testing.T, ctx context.Context, database *Store) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(
			(to_jsonb(l) - '{proved_after_raw,proved_after_receipt,proved_after_guid,request_retained_through,request_earliest_at}'::text[])::text, '; ' order by l.id), '')
		from ci_loss_recovery l`).Scan(&rows); err != nil {
		t.Fatalf("read the work rows: %v", err)
	}
	return rows
}

// copyDeliveryLaneFunctions is the md5 of the definition of each function of the public schema whose
// name starts with ci_, by name and identity arguments.
func copyDeliveryLaneFunctions(t *testing.T, ctx context.Context, database *Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select p.proname::text || '(' || pg_get_function_identity_arguments(p.oid) || ')',
			md5(pg_get_functiondef(p.oid))
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and starts_with(p.proname::text, 'ci_')`)
	if err != nil {
		t.Fatalf("read the ci_ functions: %v", err)
	}
	defer rows.Close()
	definitions := map[string]string{}
	for rows.Next() {
		var name, digest string
		if err := rows.Scan(&name, &digest); err != nil {
			t.Fatalf("read a ci_ function: %v", err)
		}
		definitions[name] = digest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ci_ functions: %v", err)
	}
	return definitions
}

// copyDeliveryFunctionChanges names each function whose definition differs between before and
// after, or that only one of them has, in name order.
func copyDeliveryFunctionChanges(before, after map[string]string) []string {
	var changed []string
	for name, digest := range before {
		if after[name] != digest {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, found := before[name]; !found {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

// O-3 (design r8 §4.11, with the fixture of review item E and POLL ruling E): migration
// 20261230053829 alters ci_event_positions before ci_loss_recovery. That is the order in which the CI
// intake's watch takes them: it locks its position row, then inserts work rows into
// ci_loss_recovery, then gap rows into ci_event_gaps. A watch holds only its copy position row
// (for update). The migration waits for ci_event_positions behind the watch's backend. While it
// waits, it holds no lock on ci_loss_recovery or ci_event_gaps that an insert waits for. The watch
// then inserts a work row and a gap row and commits, with no deadlock and no wait. The migration then
// completes, and the nine new columns exist. The wait is the fixture's control: a migration that
// ends before it waits behind the watch fails the test, so the watch writes beside a waiting
// migration. Control: at 20261230053321 the schema has none of the new columns, so the column read
// can fail.
// Red on PR-α: MigrateThrough(20261230053829) fails at once (no such migration), before any wait.
// Mutants: ci_loss_recovery altered before ci_event_positions in the up file. The migration then
// holds AccessExclusiveLock on ci_loss_recovery while it waits for the position row (the lock read
// fails). The watch's work-row insert then waits for the migration: a deadlock (40P01 in the watch
// or in the migration; fails). An alteration of ci_event_gaps ahead of the positions statement fails
// the same lock read.
func TestTheCopyDeliveryMigrationWaitsForAPositionWatchWithoutDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidenceVersion)
	if present := copyDeliveryColumnsPresent(t, ctx, database); len(present) != 0 {
		t.Fatalf("control: at %d the schema already has %v, so finding the new columns after the migration proves nothing", laneEvidenceVersion, present)
	}
	execFixture(t, ctx, database, "insert the copy position", `insert into ci_event_positions
			(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ('dispatch-ci-copies', 0, 1, 1, now(), now())`)
	const (
		workWrite = `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			values (1, 2, 4, 4, now(), now(), 'waiting')`
		gapWrite = `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, reason)
			values (1, 2, 4, now(), now(), 'metadata_prefix')`
	)
	watch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Rollback(ctx) }()
	var pid int32
	if err := watch.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Exec(ctx, `select 1 from ci_event_positions where durable = 'dispatch-ci-copies' and worker = 0 for update`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- database.MigrateThrough(ctx, copyDeliveryVersion) }()
	type migrationWait struct{ relation, held, readErr string }
	seen := testwait.UntilBeforeAnswer(t, "the migration to wait for a lock behind the watch's backend", "the migration", done, func() (migrationWait, bool) {
		var w migrationWait
		if err := database.Pool.QueryRow(ctx, `with waiter as (
				select l.pid, l.relation from pg_locks l
				where l.locktype = 'relation' and not l.granted
					and l.database = (select oid from pg_database where datname = current_database())
					and $1 = any(pg_blocking_pids(l.pid))
				limit 1)
			select coalesce((select relation::regclass::text from waiter), ''),
				coalesce((select string_agg(g.relation::regclass::text || ' ' || g.mode, ', ' order by g.relation::regclass::text, g.mode)
					from pg_locks g join waiter on g.pid = waiter.pid
					where g.granted and g.locktype = 'relation'
						and g.database = (select oid from pg_database where datname = current_database())
						and g.relation in ('ci_loss_recovery'::regclass, 'ci_event_gaps'::regclass)
						and g.mode in ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')), '')`,
			pid).Scan(&w.relation, &w.held); err != nil {
			w.readErr = "the lock read failed: " + err.Error()
			return w, false
		}
		return w, w.relation != ""
	})
	if seen.relation != "ci_event_positions" {
		t.Errorf("the migration waits behind the watch's backend %d for %s, want ci_event_positions, the table the watch took first", pid, seen.relation)
	}
	if seen.held != "" {
		t.Errorf("while it waits behind the watch the migration holds %s, which the watch's work-row or gap-row insert waits for", seen.held)
	}
	if _, err := watch.Exec(ctx, workWrite); err != nil {
		t.Errorf("the watch's work-row insert beside the waiting migration: %v", err)
	}
	if _, err := watch.Exec(ctx, gapWrite); err != nil {
		t.Errorf("the watch's gap-row insert beside the waiting migration: %v", err)
	}
	if err := watch.Commit(ctx); err != nil {
		t.Errorf("commit the watch beside the migration: %v", err)
	}
	if err := testwait.Receive(t, "the migration to end after the watch committed", done); err != nil {
		t.Fatalf("the migration beside the watch: %v", err)
	}
	var work, gaps int64
	if err := database.Pool.QueryRow(ctx, `select
			(select count(*) from ci_loss_recovery where stream_epoch = 1 and first_seq = 2 and last_seq = 4),
			(select count(*) from ci_event_gaps where stream_epoch = 1 and first_seq = 2 and last_seq = 4)`).Scan(&work, &gaps); err != nil {
		t.Fatalf("read the watch's rows after the migration: %v", err)
	}
	if work != 1 || gaps != 1 {
		t.Errorf("after the migration the watch's work row is stored %d times and its gap row %d times, want each once", work, gaps)
	}
	var want []string
	for _, table := range copyDeliveryColumns {
		for _, column := range table.columns {
			want = append(want, table.table+"."+column)
		}
	}
	present := copyDeliveryColumnsPresent(t, ctx, database)
	slices.Sort(want)
	slices.Sort(present)
	if !slices.Equal(present, want) {
		t.Errorf("after the migration the schema has %v of the new columns, want %v", present, want)
	}
}

// X-2 (design r8 §4.6): rows PR-α stored keep their state across migration 20261230053829, and a
// delivery proof then releases only the alarm whose anchor it proves. At 20261230053321, under a
// lane activation, the store has PR-α-shaped rows. (a) An anchored age alarm at 6 (unmeasured,
// reason oldest_uncommitted, counted; it ends at minute 60) and a metadata_prefix 6..8 (measured,
// counted) whose work row 6..8 is covered: held, because a metadata prefix never locates the anchor
// (item 7). (b) The operator-row control: an anchored alarm at 26 (it ends at minute 40) and an
// operator_purge row 26..28 whose work row 26..28 is covered: held. The hold reads minute 60, the
// later end of the two held alarms. After the migration the hold is the same. Every gap row is the
// same (laneEvidenceGapRows, and every column of each row), every work row is the same in the
// columns PR-α has, and no ci_ function changes. Then a delivery proof 6..8 is stored as
// cievents.InsertCIGap stores it (reason retention_prefix, measured, durable_proved), and counted.
// The work row 6..8 is already covered, so the alarm at 6 is released: the hold moves to minute 40,
// the end of the control alarm, which stays held. Every row PR-α wrote is unchanged. Each row ends at
// a minute of its own (prefix 20, control alarm 40, operator row 55, alarm 60, proof 80), so a hold
// names the one row that holds it.
// Red on PR-α: MigrateThrough(20261230053829) fails, no such migration.
// Mutants: the migration alters a ci_event_gaps column (the gap rows' columns change; fails); it
// replaces a lane function, for example ci_lane_proved reading every measured row as a proof (the
// definitions change, and both alarms release, so the hold after the migration reads NULL; fails);
// it updates stored gap or work rows (the rows change; fails).
func TestTheCopyDeliveryMigrationKeepsLaneEvidenceRowsAndADeliveryProofReleasesOnlyItsAlarm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidenceVersion)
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
	coverLaneEvidenceWork(t, ctx, database, 1, 6, 8)
	coverLaneEvidenceWork(t, ctx, database, 1, 26, 28)
	bothHeld := new(at(60))
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, bothHeld) {
		t.Errorf("at %d the hold reads %s, want %s: the end of the alarm at 6, the later of the two held alarms",
			laneEvidenceVersion, laneEvidenceHoldText(got), laneEvidenceHoldText(bothHeld))
	}
	rows := laneEvidenceGapRows(t, ctx, database)
	gaps := copyDeliveryGapState(t, ctx, database, written)
	work := copyDeliveryWorkState(t, ctx, database)
	functions := copyDeliveryLaneFunctions(t, ctx, database)
	if _, found := functions["ci_lane_gap_to()"]; !found {
		t.Fatalf("control: the function read finds %d ci_ functions and no ci_lane_gap_to(), so an unchanged read proves nothing", len(functions))
	}

	if err := database.MigrateThrough(ctx, copyDeliveryVersion); err != nil {
		t.Fatalf("migrate through %d: %v", copyDeliveryVersion, err)
	}
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, bothHeld) {
		t.Errorf("after the migration the hold reads %s, want %s: no stored row changes release state",
			laneEvidenceHoldText(got), laneEvidenceHoldText(bothHeld))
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
		t.Errorf("the migration changed the ci_ functions %v, want none: no function of the lane changes", changed)
	}

	execFixture(t, ctx, database, "store the delivery proof 6..8 as cievents.InsertCIGap stores it, counted",
		`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, counted_at,
			unmeasured, unapplied_from, operator_purge, reason, durable_proved)
		values (1, 6, 8, $1, $2, null, $2, false, null, false, 'retention_prefix', true)`, at(65), at(80))
	if got, want := laneEvidenceHold(t, ctx, database), new(at(40)); !sameLaneHold(got, want) {
		t.Errorf("with the delivery proof 6..8 the hold reads %s, want %s: the alarm at 6 is released and the control alarm at 26 still holds",
			laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	if after := copyDeliveryGapState(t, ctx, database, written); after != gaps {
		t.Errorf("the gap rows PR-α wrote changed after the delivery proof:\nbefore %s\nafter  %s", gaps, after)
	}
	if after := copyDeliveryWorkState(t, ctx, database); after != work {
		t.Errorf("the work rows PR-α wrote changed after the delivery proof:\nbefore %s\nafter  %s", work, after)
	}
}

func TestTheCopyDeliveryMigrationPreservesOnlyRecordedRequestAuthority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, laneEvidenceVersion)
	at := laneEvidenceAt
	execFixture(t, ctx, database, "record historical untyped gaps",
		`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		values (1, 16, 17, $1, $3), (1, 46, 48, $2, $3)`, at(12), at(29), at(50))
	for _, g := range []laneEvidenceRow{
		{first: 6, last: 8, from: at(10), to: at(20), reason: "metadata_prefix"},
		{first: 16, last: 17, from: at(10), to: at(25), reason: "consumer_recreated", unmeasured: true},
		{first: 26, last: 28, from: at(5), to: at(30), reason: "consumer_recreated", unmeasured: true},
		{first: 26, last: 28, from: at(15), to: at(35), reason: "operator_purge", operator: true},
		{first: 26, last: 28, from: at(12), to: at(40), reason: "operator_purge", operator: true},
		{first: 35, last: 39, from: at(15), to: at(40), reason: "operator_purge", operator: true},
	} {
		insertEvidenceGap(t, ctx, database, g)
	}
	execFixture(t, ctx, database, "record the prefixes and both guarded replacements",
		`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		values (1, 6, 8, 20, $1, $4, 'waiting'), (1, 16, 17, 17, $2, $4, 'waiting'),
			(1, 26, 28, 28, $3, $4, 'waiting'), (1, 36, 38, 40, $5, $6, 'waiting'),
			(1, 46, 48, 51, $7, $6, 'waiting')`,
		at(10), at(10), at(5), at(30), at(25), at(50), at(31))
	execFixture(t, ctx, database, "record that the earlier repair checked both the prefix and the guarded range",
		`update ci_loss_recovery set phase='ready', receipt_covered_at=$1, receipt_covered_epoch=91 where first_seq in (6, 26)`,
		at(52))
	if err := database.MigrateThrough(ctx, copyDeliveryVersion); err != nil {
		t.Fatalf("migrate through %d: %v", copyDeliveryVersion, err)
	}
	for _, want := range []struct {
		first, watermark int64
		earliest         *time.Time
	}{{6, 20, new(at(10))}, {16, 0, nil}, {26, 0, new(at(15))}, {36, 40, new(at(25))}, {46, 51, new(at(31))}} {
		var watermark int64
		var earliest *time.Time
		if err := database.Pool.QueryRow(ctx, `select coalesce(request_retained_through,0), request_earliest_at
			from ci_loss_recovery where stream_epoch=1 and first_seq=$1`, want.first).Scan(&watermark, &earliest); err != nil {
			t.Fatalf("read request authority for range starting at %d: %v", want.first, err)
		}
		if watermark != want.watermark || !sameLaneHold(earliest, want.earliest) {
			t.Errorf("request authority for range starting at %d = %d, %s, want %d, %s",
				want.first, watermark, laneEvidenceHoldText(earliest), want.watermark, laneEvidenceHoldText(want.earliest))
		}
	}
	for _, want := range []struct {
		first, epoch int64
		covered      *time.Time
	}{{6, 91, new(at(52))}, {26, 0, nil}} {
		var epoch int64
		var covered *time.Time
		if err := database.Pool.QueryRow(ctx, `select request_receipt_covered_epoch, request_receipt_covered_at
			from ci_loss_recovery where stream_epoch=1 and first_seq=$1`, want.first).Scan(&epoch, &covered); err != nil {
			t.Fatal(err)
		}
		if epoch != want.epoch || !sameLaneHold(covered, want.covered) {
			t.Errorf("request receipt coverage for range starting at %d = %d, %s; want %d, %s",
				want.first, epoch, laneEvidenceHoldText(covered), want.epoch, laneEvidenceHoldText(want.covered))
		}
	}
}

// The read role dispatch_reader, which exists on the test server, can read each column migration
// 20261230053829 adds, as the migration grants when the role exists (design r8 §5.1): on
// ci_event_positions delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch,
// delivered_consumer_created and held_jumps; on ci_loss_recovery proved_after_raw,
// proved_after_receipt and proved_after_guid. A member of dispatch_reader selects them, and reads the
// lane hold. ci_lane_gap_to passes whole ci_loss_recovery rows to ci_loss_range_covered, and a
// whole-row reference needs select on every column (design r8 §5.2), so a new work-row column
// without a grant breaks the reader's hold.
// Controls: dispatch_reader exists; a withheld credential column reads as not granted; and with
// select (held_jumps) on ci_event_positions or select (proved_after_guid) on ci_loss_recovery revoked
// in a child transaction, the same read (and the hold, for the work-row column) fails with
// insufficient_privilege.
// Red on PR-α: the columns do not exist. Mutants: the grant without a column (has_column_privilege
// reads it not granted, and the member's select fails; without a ci_loss_recovery column the hold
// fails too); the role check inverted (no column is granted).
func TestTheReadRoleReadsTheCopyDeliveryColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMigratedTestStore(t, copyDeliveryVersion)
	var exists bool
	if err := st.Pool.QueryRow(ctx, `select to_regrole('dispatch_reader') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("dispatch_reader does not exist on the test server, so the migration's grant was not exercised")
	}
	read := map[string]string{}
	for _, table := range copyDeliveryColumns {
		for _, column := range table.columns {
			var granted bool
			if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.' || $1::text, $2::text, 'SELECT')`,
				table.table, column).Scan(&granted); err != nil {
				t.Fatalf("read the grant of %s.%s: %v", table.table, column, err)
			}
			if !granted {
				t.Errorf("dispatch_reader cannot select %s.%s", table.table, column)
			}
		}
		read[table.table] = "select " + strings.Join(table.columns, ", ") + " from public." + table.table
	}
	var withheld bool
	if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.agent_tokens', 'token_hash', 'SELECT')`).Scan(&withheld); err != nil {
		t.Fatal(err)
	}
	if withheld {
		t.Error("control: the probe reads the withheld agent_tokens.token_hash as granted, so a grant it reads proves nothing")
	}
	insertEvidenceGap(t, ctx, st, laneEvidenceRow{first: 6, last: 8, from: laneEvidenceAt(10), to: laneEvidenceAt(20), reason: "metadata_prefix"})
	execFixture(t, ctx, st, "insert the copy position", `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch)
		values ('dispatch-ci-copies', 0, 5, $1, $1, 1)`, laneEvidenceAt(9))
	execFixture(t, ctx, st, "insert a work row", `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		values (1, 6, 8, 8, $1, $2, 'waiting')`, laneEvidenceAt(10), laneEvidenceAt(20))
	const hold = "select ci_lane_gap_to()"
	positions, work := read["ci_event_positions"], read["ci_loss_recovery"]
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	for _, query := range []string{positions, work, hold} {
		if err := readAs(t, tx, role, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
	for _, control := range []struct{ revoke, query string }{
		{"revoke select (held_jumps) on public.ci_event_positions from dispatch_reader", positions},
		{"revoke select (proved_after_guid) on public.ci_loss_recovery from dispatch_reader", work},
		{"revoke select (proved_after_guid) on public.ci_loss_recovery from dispatch_reader", hold},
	} {
		child, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readerSQL(t, child, control.revoke)
		if err := readAs(t, child, role, control.query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: after %s, %s as a member of dispatch_reader: %v, want permission denied", control.revoke, control.query, err)
		}
		if err := child.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// Migration 20261230053829 has no down file (POLL ruling F: no down migration).
// TestEveryDownFileRestoresTheSchemaBeforeItsUp walks only the migrations that have one, and its
// inventory compares the down files it ran with the *.down.sql files of the directory, so this
// migration needs none. Control: the gap cover migration, which has one, reads as having it.
// Red on PR-α: no embedded migration carries the version. No mutant: a mutant cannot add a file.
func TestTheCopyDeliveryMigrationHasNoDownFile(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	down := map[int]string{}
	for _, migration := range migrations {
		if migration.Version == copyDeliveryVersion || migration.Version == gapCoverVersion {
			down[migration.Version] = migration.DownName
		}
	}
	name, found := down[copyDeliveryVersion]
	if !found {
		t.Fatalf("no embedded migration carries version %d", copyDeliveryVersion)
	}
	if want := "20261228151437_ci_lane_gap_cover.down.sql"; down[gapCoverVersion] != want {
		t.Fatalf("control: the gap cover migration reads down file %q, want %q", down[gapCoverVersion], want)
	}
	if name != "" {
		t.Errorf("migration %d has the down file %s, want none", copyDeliveryVersion, name)
	}
}

// Stored rows across migration 20261230053829 (design r8 §5.1). A copy position and a work row
// stored at 20261230053321 read, after it, no saved delivery (delivered_seq, delivered_consumer_seq,
// delivered_at, delivered_epoch and delivered_consumer_created null), no held jumps (held_jumps is
// the empty JSON array), and a stage-1 cursor at its start (proved_after_raw 0, proved_after_receipt
// 0, proved_after_guid the empty string). The position carries an applied sequence, a consumer and
// publish provenance, and the work row a gated-scan cursor past its start (after_* 12, 34,
// "receipt-34"), so a migration that fills the new columns from them reads them; both keep their
// own columns.
// Red on PR-α: MigrateThrough(20261230053829) fails, no such migration.
// Mutants: held_jumps added with a default other than the empty array, or nullable with none (it
// reads null); a proved_after_* default other than 0 or the empty string; the migration filling the
// delivered pair from the applied position, or the stage-1 cursor from after_* (each fails its
// read).
func TestTheCopyDeliveryMigrationGivesStoredRowsNoDeliveryAndAStageOneCursorAtItsStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidenceVersion)
	at := laneEvidenceAt
	execFixture(t, ctx, database, "insert the copy position as the evidence model leaves it after an apply", `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created,
				behind_since, last_applied_published_epoch, last_applied_published_bound)
		values ('dispatch-ci-copies', 0, 5, $1, $1, 5, 1, 7, $1, 1, $1)`, at(9))
	execFixture(t, ctx, database, "insert a work row whose gated scan has passed its start", `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, after_raw, after_receipt, after_guid)
		values (1, 6, 8, 8, $1, $2, 'ready', 12, 34, 'receipt-34')`, at(10), at(20))
	if err := database.MigrateThrough(ctx, copyDeliveryVersion); err != nil {
		t.Fatalf("migrate through %d: %v", copyDeliveryVersion, err)
	}

	var (
		seq, consumerSeq, epoch, consumerCreated *int64
		deliveredAt                              *time.Time
		noJumps                                  bool
		jumps                                    string
		applied                                  int64
	)
	if err := database.Pool.QueryRow(ctx, `select delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch,
			delivered_consumer_created, coalesce(held_jumps = '[]'::jsonb, false), coalesce(held_jumps::text, 'NULL'), last_applied_seq
		from ci_event_positions where durable = 'dispatch-ci-copies' and worker = 0`).Scan(
		&seq, &consumerSeq, &deliveredAt, &epoch, &consumerCreated, &noJumps, &jumps, &applied); err != nil {
		t.Fatalf("read the copy position after the migration: %v", err)
	}
	if seq != nil || consumerSeq != nil || deliveredAt != nil || epoch != nil || consumerCreated != nil {
		t.Errorf("the stored copy position reads a saved delivery (seq %s, consumer seq %s, at %s, epoch %s, consumer created %s), want none",
			laneEvidenceText(seq), laneEvidenceText(consumerSeq), laneEvidenceText(deliveredAt), laneEvidenceText(epoch), laneEvidenceText(consumerCreated))
	}
	if !noJumps {
		t.Errorf("the stored copy position reads held_jumps %s, want []", jumps)
	}
	if applied != 5 {
		t.Errorf("the stored copy position reads last_applied_seq %d, want 5, as stored", applied)
	}

	var (
		provedRaw, provedReceipt *int64
		provedGUID               *string
		afterRaw, afterReceipt   int64
		afterGUID                string
	)
	if err := database.Pool.QueryRow(ctx, `select proved_after_raw, proved_after_receipt, proved_after_guid, after_raw, after_receipt, after_guid
		from ci_loss_recovery where stream_epoch = 1 and first_seq = 6 and last_seq = 8`).Scan(
		&provedRaw, &provedReceipt, &provedGUID, &afterRaw, &afterReceipt, &afterGUID); err != nil {
		t.Fatalf("read the work row after the migration: %v", err)
	}
	if provedRaw == nil || *provedRaw != 0 || provedReceipt == nil || *provedReceipt != 0 || provedGUID == nil || *provedGUID != "" {
		t.Errorf("the stored work row reads the stage-1 cursor (%s, %s, %q), want (0, 0, \"\")",
			laneEvidenceText(provedRaw), laneEvidenceText(provedReceipt), laneEvidenceText(provedGUID))
	}
	if afterRaw != 12 || afterReceipt != 34 || afterGUID != "receipt-34" {
		t.Errorf("the stored work row reads the gated-scan cursor (%d, %d, %q), want (12, 34, \"receipt-34\"), as stored", afterRaw, afterReceipt, afterGUID)
	}
}
