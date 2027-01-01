package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const testArchiveDigest = "sha256:1100000000000000000000000000000000000000000000000000000000000000"

func receiptOfRun(key string, attempt int64) ApplyReceipt {
	return ApplyReceipt{
		OriginRepositoryID: 171972716, RunID: 900, RunAttempt: attempt,
		RecordKey: key, ArchiveDigest: testArchiveDigest,
	}
}

func admitReceipts(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := SwitchDeployPointer(ctx, pool, true, true, "build-a"); err != nil {
		t.Fatalf("admit Apply receipts: %v", err)
	}
}

func pointerOf(t *testing.T, ctx context.Context, pool *store.Pool, program string) int64 {
	t.Helper()
	deploy, err := CurrentDeployByPointer(ctx, pool, "acme/widgets", program)
	if err != nil {
		t.Fatalf("read the pointer of %s: %v", program, err)
	}
	return deploy.ID
}

func currentRowsOf(t *testing.T, ctx context.Context, pool *store.Pool, program string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where repo = 'acme/widgets' and program = $1 and current`, program).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func deployRowsOf(t *testing.T, ctx context.Context, pool *store.Pool, program string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where repo = 'acme/widgets' and program = $1`, program).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestReceiptsAndThePointerAreAdmittedByOneSwitch: before the switch a receipt is refused and
// writes nothing, and current is read as the greatest (deployed_at, id), as the release before
// this one reads it. The switch turns both on together.
func TestReceiptsAndThePointerAreAdmittedByOneSwitch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	first, created, err := RecordDeploy(ctx, pool, broker, routeDeploy("renderer", 1))
	if err != nil || !created {
		t.Fatalf("record the first deploy = created %v, %v", created, err)
	}
	if _, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 2), receiptOfRun("before", 1)); !errors.Is(err, ErrDeployReceiptsNotAdmitted) {
		t.Fatalf("a receipt before the switch answered %v; want ErrDeployReceiptsNotAdmitted", err)
	}
	if rows := deployRowsOf(t, ctx, pool, "renderer"); rows != 1 {
		t.Fatalf("a refused receipt left %d rows, want only the first deploy", rows)
	}
	var receipts int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where receipt_run_id is not null`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("a refused receipt stored %d receipt rows, %v; want none", receipts, err)
	}
	switch switched, err := DeployPointerSwitched(ctx, pool); {
	case err != nil:
		t.Fatal(err)
	case switched:
		t.Fatal("receipts are admitted before any switch")
	}
	later, _, err := RecordDeploy(ctx, pool, broker, routeDeploy("renderer", 2))
	if err != nil {
		t.Fatal(err)
	}
	read, err := CurrentDeploys(ctx, pool, "acme/widgets")
	if err != nil || len(read) != 1 || read[0].ID != later.ID {
		t.Fatalf("before the switch the current deploy is %+v, %v; want the greatest row %d", read, err, later.ID)
	}

	admitReceipts(t, ctx, pool)
	stored, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 3), receiptOfRun("after", 1))
	if err != nil || stored.Status != ReceiptStored || stored.Outcome != OrderCurrent {
		t.Fatalf("a receipt after the switch answered %+v, %v; want a stored row that is current", stored, err)
	}
	if pointerOf(t, ctx, pool, "renderer") != stored.Deploy.ID || stored.Deploy.ID == first.ID {
		t.Fatalf("the pointer names %d; want the receipt's row %d", pointerOf(t, ctx, pool, "renderer"), stored.Deploy.ID)
	}
}

// TestAnOldServersWriteIsReconciledBeforeTheSwitch is the contract's planted old-server write: a
// row written the way the release before this one writes one leaves the pointer behind, the switch
// refuses while that is so, and the reconcile corrects it under the writers' locks.
func TestAnOldServersWriteIsReconciledBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	kept, _, err := RecordDeploy(ctx, pool, broker, routeDeploy("renderer", 1))
	if err != nil {
		t.Fatal(err)
	}
	silent, err := SwitchDeployPointer(ctx, pool, true, false, "build-a")
	if err != nil || len(silent.Reconciled) != 0 || silent.Pairs != 1 {
		t.Fatalf("a reconcile with nothing planted answered %+v, %v; want one pair and no correction", silent, err)
	}

	planted := routeDeploy("renderer", 9)
	var plantedID int64
	if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
		values ($1, $2, $3, $4, 'route', '', '{"kind":"system","id":"old-server"}'::jsonb, now()) returning id`,
		planted.Repo, planted.Program, planted.Commit, planted.DeployedAt).Scan(&plantedID); err != nil {
		t.Fatal(err)
	}
	if pointerOf(t, ctx, pool, "renderer") != kept.ID {
		t.Fatalf("the old server's write moved the pointer to %d; want it left at %d", pointerOf(t, ctx, pool, "renderer"), kept.ID)
	}
	refused, err := SwitchDeployPointer(ctx, pool, false, true, "build-a")
	disagree := (*DeployPointerNotReconciled)(nil)
	if !errors.As(err, &disagree) || len(disagree.Disagreements) != 1 ||
		disagree.Disagreements[0].Pointer != kept.ID || disagree.Disagreements[0].Latest != plantedID {
		t.Fatalf("the switch without a reconcile answered %+v, %v; want a refusal naming the planted pair", refused, err)
	}
	switch switched, err := DeployPointerSwitched(ctx, pool); {
	case err != nil:
		t.Fatal(err)
	case switched:
		t.Fatal("a refused switch admitted receipts")
	}

	done, err := SwitchDeployPointer(ctx, pool, true, true, "build-a")
	if err != nil || !done.Switched || len(done.Reconciled) != 1 || done.Reconciled[0].Latest != plantedID {
		t.Fatalf("the switch with a reconcile answered %+v, %v; want the planted pair corrected and the switch thrown", done, err)
	}
	byPointer, err := CurrentDeployByPointer(ctx, pool, "acme/widgets", "renderer")
	if err != nil {
		t.Fatal(err)
	}
	byLatest, err := CurrentDeployByLatest(ctx, pool, "acme/widgets", "renderer")
	if err != nil {
		t.Fatal(err)
	}
	if byPointer.ID != plantedID || byLatest.ID != plantedID {
		t.Fatalf("after the reconcile the readers answer %d and %d; want the planted row %d", byPointer.ID, byLatest.ID, plantedID)
	}
}

// TestOrderingAtAPairThatHoldsAReceipt is the contract's ordering: only a strictly later Apply
// completion promotes, and a row that does not promote owes no fan-out.
func TestOrderingAtAPairThatHoldsAReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	applied := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	post := func(key string, commit int, at time.Time) StoredReceipt {
		t.Helper()
		deploy := routeDeploy("renderer", commit)
		deploy.DeployedAt = at
		stored, err := RecordReceiptDeploy(ctx, pool, broker, deploy, receiptOfRun(key, 1))
		if err != nil {
			t.Fatalf("record %s: %v", key, err)
		}
		return stored
	}
	owesFanOut := func(id int64) bool {
		t.Helper()
		var owed bool
		if err := pool.QueryRow(ctx, `select fanned_out_at is null from deploys where id = $1`, id).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}

	first := post("empty-pair", 1, applied)
	if first.Outcome != OrderCurrent || pointerOf(t, ctx, pool, "renderer") != first.Deploy.ID || !owesFanOut(first.Deploy.ID) {
		t.Fatalf("the first Apply of a pair answered %s and owes fan-out %t; want current, owed", first.Outcome, owesFanOut(first.Deploy.ID))
	}
	later := post("later", 2, applied.Add(time.Minute))
	if later.Outcome != OrderCurrent || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID || !owesFanOut(later.Deploy.ID) {
		t.Fatalf("a later Apply answered %s and left the pointer at %d; want current and its own row %d",
			later.Outcome, pointerOf(t, ctx, pool, "renderer"), later.Deploy.ID)
	}
	earlier := post("earlier", 3, applied)
	if earlier.Outcome != OrderSuperseded || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID || owesFanOut(earlier.Deploy.ID) {
		t.Fatalf("an earlier Apply answered %s, left the pointer at %d and owes fan-out %t; want superseded, the pointer held and no debt",
			earlier.Outcome, pointerOf(t, ctx, pool, "renderer"), owesFanOut(earlier.Deploy.ID))
	}
	tied := post("tied", 4, applied.Add(time.Minute))
	if tied.Outcome != OrderSameClock || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID || owesFanOut(tied.Deploy.ID) {
		t.Fatalf("an Apply at the incumbent's second answered %s and owes fan-out %t; want same_clock and no debt",
			tied.Outcome, owesFanOut(tied.Deploy.ID))
	}
	inside := post("inside-a-microsecond", 7, applied.Add(time.Minute).Add(500*time.Nanosecond))
	if inside.Outcome != OrderSameClock || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID || owesFanOut(inside.Deploy.ID) {
		t.Fatalf("an Apply 500 ns after the incumbent answered %s, left the pointer at %d and owes fan-out %t; want same_clock, the pointer held and no debt, since PostgreSQL stores both at the same microsecond",
			inside.Outcome, pointerOf(t, ctx, pool, "renderer"), owesFanOut(inside.Deploy.ID))
	}

	stamped := routeDeploy("worker", 5)
	stamped.DeployedAt = applied.Add(time.Hour)
	legacy, _, err := RecordDeploy(ctx, pool, broker, stamped)
	if err != nil {
		t.Fatal(err)
	}
	unproved := routeDeploy("worker", 6)
	unproved.DeployedAt = applied
	unresolved, err := RecordReceiptDeploy(ctx, pool, broker, unproved, receiptOfRun("unproved", 1))
	if err != nil {
		t.Fatal(err)
	}
	if unresolved.Outcome != OrderUnresolved || pointerOf(t, ctx, pool, "worker") != legacy.ID || owesFanOut(unresolved.Deploy.ID) {
		t.Fatalf("an Apply against a server-stamped row answered %s and left the pointer at %d; want order_unresolved and row %d",
			unresolved.Outcome, pointerOf(t, ctx, pool, "worker"), legacy.ID)
	}
	for _, program := range []string{"renderer", "worker"} {
		if rows := currentRowsOf(t, ctx, pool, program); rows != 1 {
			t.Errorf("after its posts %s has %d rows marked current; want 1", program, rows)
		}
	}
}

// TestAnotherWriterReplayingAStoredKeyIsAConflict is the contract's Identity: the writer is a
// checked fact of the Apply, so the same durable key from a newly configured service or session is
// conflicting evidence, not that Apply again.
func TestAnotherWriterReplayingAStoredKeyIsAConflict(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	applied := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	first := routeDeploy("renderer", 1)
	first.DeployedAt = applied
	stored, err := RecordReceiptDeploy(ctx, pool, broker, first, receiptOfRun("apply-one", 1))
	if err != nil {
		t.Fatalf("store the first Apply: %v", err)
	}

	same := first
	again, err := RecordReceiptDeploy(ctx, pool, broker, same, receiptOfRun("apply-one", 1))
	if err != nil || again.Deploy.ID != stored.Deploy.ID || again.Status != ReceiptAlreadyStore {
		t.Fatalf("the recorder's own retry answered %+v, %v; want row %d already_stored", again, err, stored.Deploy.ID)
	}

	other := first
	service := "example-org/deployment/.github/workflows/other.yaml@refs/heads/main"
	other.RecordedBy = model.Actor{Kind: "service", ID: "another-session", Service: &service, Proven: true}
	replayed, err := RecordReceiptDeploy(ctx, pool, broker, other, receiptOfRun("apply-one", 1))
	conflict := (*DeployReceiptConflict)(nil)
	if !errors.As(err, &conflict) || conflict.Field != "writer" || conflict.Stored.ID != stored.Deploy.ID {
		t.Fatalf("another writer replaying the key answered %+v, %v; want a conflict naming the writer at row %d",
			replayed, err, stored.Deploy.ID)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where program = 'renderer'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the refused replay left %d rows; want the one stored row", rows)
	}
}

// TestAReRunThatMovesItsRowBehindARunnerUpKeepsThePointer is the contract's synthetic delivery
// program: the reconciler's in-place backward move recomputes the pointer, and the transaction
// says so for the row it did not write.
func TestAReRunThatMovesItsRowBehindARunnerUpKeepsThePointer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	broker := events.NewBroker()
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	seedDeployRun(t, ctx, pool, 200, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 2 {
		t.Fatalf("record the two runs = %d, %v; want 2", recorded, err)
	}
	runner := func(runID int64) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `select id from deploys where source = 'delivery_run' and run_id = $1`, runID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if pointerOf(t, ctx, pool, "delivery") != runner(100) {
		t.Fatalf("the pointer names %d; want run 100's row %d, the greatest completion", pointerOf(t, ctx, pool, "delivery"), runner(100))
	}
	before := deployWrittenSelections(t, ctx, pool)

	seedDeployRunAttempt(t, ctx, pool, 100, new(2), base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where repo = 'acme/widgets' and run_id = 100`,
		fmt.Sprintf("%040d", 300)); err != nil {
		t.Fatal(err)
	}
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 1 {
		t.Fatalf("record the rerun = %d, %v; want 1", recorded, err)
	}
	var moved time.Time
	if err := pool.QueryRow(ctx, `select deployed_at from deploys where id = $1`, runner(100)).Scan(&moved); err != nil {
		t.Fatal(err)
	}
	if !moved.Equal(base.Add(2 * time.Hour)) {
		t.Fatalf("the rerun left run 100's row at %s; this case needs it moved back to %s", moved, base.Add(2*time.Hour))
	}
	if pointerOf(t, ctx, pool, "delivery") != runner(200) || currentRowsOf(t, ctx, pool, "delivery") != 1 {
		t.Fatalf("after the backward move the pointer names %d of %d current rows; want run 200's row %d alone, which today's selection names",
			pointerOf(t, ctx, pool, "delivery"), currentRowsOf(t, ctx, pool, "delivery"), runner(200))
	}
	after := deployWrittenSelections(t, ctx, pool)[len(before):]
	demoted, promoted := 0, 0
	for _, written := range after {
		if written.id == runner(100) && !written.current {
			demoted++
		}
		if written.id == runner(200) && written.current {
			promoted++
		}
	}
	if demoted != 1 || promoted != 1 {
		t.Fatalf("the rerun appended %+v; want one deploy.written saying run 100 is not current and one saying run 200 is", after)
	}
}

type deploySelection struct {
	id      int64
	current bool
}

func deployWrittenSelections(t *testing.T, ctx context.Context, pool *store.Pool) []deploySelection {
	t.Helper()
	rows, err := pool.Query(ctx, `select payload from events where type = $1 order by id`, model.DeployWrittenEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var written []deploySelection
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var decoded model.DeployWrittenEventPayload
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatal(err)
		}
		written = append(written, deploySelection{id: decoded.ID, current: decoded.Current})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(written) == 0 {
		t.Log("no deploy.written event is stored yet")
	}
	return written
}

const deploysCurrentMigration = "20270101022739_deploys_current_and_receipts"

func wantConstraint(t *testing.T, what string, err error, code, constraint string) {
	t.Helper()
	refused := (*pgconn.PgError)(nil)
	if !errors.As(err, &refused) || refused.Code != code || refused.ConstraintName != constraint {
		t.Fatalf("%s answered %v; want SQLSTATE %s from %s", what, err, code, constraint)
	}
}

// TestTheIndexKeepsOneCurrentRowToAPair: every write leaves one row of its pair marked current, and
// deploys_current_pair refuses a second, while each pair keeps its own. On the schema with the
// separate pointer table there is no such column, and the test fails.
func TestTheIndexKeepsOneCurrentRowToAPair(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	var renderer []int64
	for _, deploy := range []model.Deploy{routeDeploy("renderer", 1), routeDeploy("renderer", 2), routeDeploy("worker", 3)} {
		written, _, err := RecordDeploy(ctx, pool, broker, deploy)
		if err != nil {
			t.Fatal(err)
		}
		if deploy.Program == "renderer" {
			renderer = append(renderer, written.ID)
		}
	}
	for _, program := range []string{"renderer", "worker"} {
		if rows := currentRowsOf(t, ctx, pool, program); rows != 1 {
			t.Fatalf("after its writes %s has %d rows marked current; want 1", program, rows)
		}
	}
	if pointerOf(t, ctx, pool, "renderer") != renderer[1] {
		t.Fatalf("renderer's current row is %d; want its later row %d", pointerOf(t, ctx, pool, "renderer"), renderer[1])
	}
	_, err := pool.Exec(ctx, `update deploys set current = true where id = $1`, renderer[0])
	wantConstraint(t, "a second current row of renderer", err, pgerrcode.UniqueViolation, "deploys_current_pair")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := pointDeploy(ctx, tx, "acme/widgets", "worker", renderer[0]); err == nil {
		t.Fatalf("pointDeploy made renderer's row %d current for worker; want a refusal", renderer[0])
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := currentRowsOf(t, ctx, pool, "worker"); rows != 1 {
		t.Fatalf("a refused pointDeploy left worker with %d current rows; want 1", rows)
	}
}

// TestAReceiptIsWholeAndItsKeyNamesOneRow: deploys_receipt_key refuses a second row of a stored
// durable key at the same pair, and deploys_receipt_whole refuses a row that holds part of a
// receipt.
func TestAReceiptIsWholeAndItsKeyNamesOneRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	legacy, _, err := RecordDeploy(ctx, pool, broker, routeDeploy("worker", 2))
	if err != nil {
		t.Fatal(err)
	}
	admitReceipts(t, ctx, pool)
	stored, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 1), receiptOfRun("keyed", 1))
	if err != nil {
		t.Fatal(err)
	}
	copyTo := func(program string) error {
		_, err := pool.Exec(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at,
				receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key, archive_digest, order_outcome, receipt_stored_at)
			select repo, $2, commit_sha, deployed_at, source, url, recorded_by, now(),
				receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key, archive_digest, 'superseded', now()
			from deploys where id = $1`, stored.Deploy.ID, program)
		return err
	}
	wantConstraint(t, "a second row of renderer's stored key", copyTo("renderer"), pgerrcode.UniqueViolation, "deploys_receipt_key")
	if err := copyTo("indexer"); err != nil {
		t.Fatalf("the same receipt at another program answered %v; want a row of its own, since the key holds the program", err)
	}
	_, err = pool.Exec(ctx, `update deploys set receipt_run_id = 5 where id = $1`, legacy.ID)
	wantConstraint(t, "a row with part of a receipt", err, pgerrcode.CheckViolation, "deploys_receipt_whole")
}

// TestTheSwitchIsOneReleasePassReceiptOfTheBuildThatRanIt: the switch is the row of
// release_pass_receipts under DeployPointerSwitchPass, and it names the build that threw it; a
// check writes none, a later switch by another build keeps the first, and the down file refuses
// while it stands. With the row gone the down file drops the columns, the control that the
// refusal comes from the row.
func TestTheSwitchIsOneReleasePassReceiptOfTheBuildThatRanIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	down, err := fs.ReadFile(store.Migrations(), "migrations/"+deploysCurrentMigration+".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	builds := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select build from release_pass_receipts where pass = $1 order by build`, DeployPointerSwitchPass)
		if err != nil {
			t.Fatal(err)
		}
		named, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return named
	}
	columns := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from information_schema.columns
			where table_schema = 'public' and table_name = 'deploys' and column_name = 'current'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if _, err := SwitchDeployPointer(ctx, pool, true, false, "build-check"); err != nil {
		t.Fatal(err)
	}
	if named := builds(); len(named) != 0 {
		t.Fatalf("a reconcile without the switch wrote the switch rows %v; want none", named)
	}
	for _, build := range []string{"build-a", "build-b"} {
		if _, err := SwitchDeployPointer(ctx, pool, true, true, build); err != nil {
			t.Fatalf("the switch by %s: %v", build, err)
		}
		if named := builds(); len(named) != 1 || named[0] != "build-a" {
			t.Fatalf("after the switch by %s the switch rows name %v; want build-a alone", build, named)
		}
	}
	if err := storetest.RunScript(ctx, pool, string(down)); err == nil || !strings.Contains(err.Error(), "Nothing was dropped") {
		t.Fatalf("the down file after the switch answered %v; want a refusal that drops nothing", err)
	}
	if columns() != 1 {
		t.Fatal("the refused down file dropped deploys.current")
	}
	if _, err := pool.Exec(ctx, `delete from release_pass_receipts where pass = $1`, DeployPointerSwitchPass); err != nil {
		t.Fatal(err)
	}
	if err := storetest.RunScript(ctx, pool, string(down)); err != nil {
		t.Fatalf("control: the down file with no switch row answered %v; want it to drop the columns", err)
	}
	if columns() != 0 {
		t.Fatal("control: the down file with no switch row left deploys.current")
	}
}
