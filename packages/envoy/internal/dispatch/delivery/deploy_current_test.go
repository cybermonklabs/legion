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
	id, err := pointedDeploy(ctx, pool, "acme/widgets", program)
	if err != nil {
		t.Fatalf("read the pointer of %s: %v", program, err)
	}
	return id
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
// this one reads it, even where deploys.current names another row. The switch turns both on
// together: after it current is read from deploys.current, even where a later tie is the greatest
// (deployed_at, id).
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
	planted := routeDeploy("renderer", 4)
	if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
		values ($1, $2, $3, $4, 'route', '', '{"kind":"system","id":"old-server"}'::jsonb, now()) returning id`,
		planted.Repo, planted.Program, planted.Commit, planted.DeployedAt).Scan(&planted.ID); err != nil {
		t.Fatal(err)
	}
	if pointerOf(t, ctx, pool, "renderer") != later.ID {
		t.Fatalf("the old server's row moved deploys.current to %d; want it left at %d", pointerOf(t, ctx, pool, "renderer"), later.ID)
	}
	wantCurrent := func(when string, want int64) {
		t.Helper()
		listed, err := CurrentDeploys(ctx, pool, "acme/widgets")
		if err != nil || len(listed) != 1 || listed[0].ID != want {
			t.Fatalf("%s the list of current deploys is %+v, %v; want row %d", when, listed, err, want)
		}
		one, err := currentDeploy(ctx, pool, "acme/widgets", "renderer")
		if err != nil || one.ID != want {
			t.Fatalf("%s the current deploy of renderer is %d, %v; want row %d", when, one.ID, err, want)
		}
	}
	wantCurrent("before the switch, with deploys.current on an earlier row,", planted.ID)

	admitReceipts(t, ctx, pool)
	stored, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 5), receiptOfRun("after", 1))
	if err != nil || stored.Status != ReceiptStored || stored.Outcome != OrderCurrent {
		t.Fatalf("a receipt after the switch answered %+v, %v; want a stored row that is current", stored, err)
	}
	if pointerOf(t, ctx, pool, "renderer") != stored.Deploy.ID || stored.Deploy.ID == first.ID {
		t.Fatalf("the pointer names %d; want the receipt's row %d", pointerOf(t, ctx, pool, "renderer"), stored.Deploy.ID)
	}
	tie := routeDeploy("renderer", 6)
	tie.DeployedAt = stored.Deploy.DeployedAt
	tied, err := RecordReceiptDeploy(ctx, pool, broker, tie, receiptOfRun("tied", 1))
	if err != nil || tied.Outcome != OrderSameClock {
		t.Fatalf("a receipt at the current row's completion answered %+v, %v; want same_clock", tied, err)
	}
	latest, err := CurrentDeployByLatest(ctx, pool, "acme/widgets", "renderer")
	if err != nil || latest.ID != tied.Deploy.ID {
		t.Fatalf("the greatest (deployed_at, id) is %d, %v; want the tie %d, so the readers differ", latest.ID, err, tied.Deploy.ID)
	}
	wantCurrent("after the switch, with a later tie as the greatest (deployed_at, id),", stored.Deploy.ID)
}

func TestThePrecedingDeployNeedsAnOrderedProductionBuild(t *testing.T) {
	t.Parallel()
	t.Run("a legacy deployment stays the predecessor of the first receipt", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		broker := events.NewBroker()
		first, created, err := RecordDeploy(ctx, pool, broker, routeDeploy("renderer", 1))
		if err != nil || !created {
			t.Fatalf("record the legacy deployment before a project names its repository: %v, %v", created, err)
		}
		admitReceipts(t, ctx, pool)
		second, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 2), receiptOfRun("second", 1))
		if err != nil || second.Outcome != OrderCurrent {
			t.Fatalf("record the first receipt: %s, %v", second.Outcome, err)
		}
		if prior, err := PreviousProductionDeploy(ctx, pool, second.Deploy); err != nil || prior.ID != first.ID {
			t.Fatalf("the first receipt returned preceding deploy %d, %v; want legacy row %d", prior.ID, err, first.ID)
		}
	})
	t.Run("adopting an older row cannot hide a legacy predecessor", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		broker := events.NewBroker()
		first := routeDeploy("renderer", 1)
		older, _, err := RecordDeploy(ctx, pool, broker, first)
		if err != nil {
			t.Fatal(err)
		}
		second, _, err := RecordDeploy(ctx, pool, broker, routeDeploy("renderer", 2))
		if err != nil {
			t.Fatal(err)
		}
		admitReceipts(t, ctx, pool)
		proof := receiptOfRun("first", 1)
		proof.Adopts = &older.ID
		adopted, err := RecordReceiptDeploy(ctx, pool, broker, first, proof)
		if err != nil || adopted.Outcome != OrderUnresolved {
			t.Fatalf("adopt an older legacy deployment: %s, %v", adopted.Outcome, err)
		}
		third, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 3), receiptOfRun("third", 1))
		if err != nil {
			t.Fatal(err)
		}
		if prior, err := PreviousProductionDeploy(ctx, pool, third.Deploy); err != nil || prior.ID != second.ID {
			t.Fatalf("adoption returned preceding deploy %d, %v; want legacy row %d", prior.ID, err, second.ID)
		}
	})
	t.Run("an unproved observation intervenes until a receipt identifies its Apply", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		broker := events.NewBroker()
		admitReceipts(t, ctx, pool)
		if _, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 1), receiptOfRun("first", 1)); err != nil {
			t.Fatal(err)
		}
		second := routeDeploy("renderer", 2)
		history, created, err := RecordDeploy(ctx, pool, broker, second)
		if err != nil || !created || history.OrderOutcome != string(OrderUnresolved) {
			t.Fatalf("record an unproved deployment: %v, %s, %v", created, history.OrderOutcome, err)
		}
		third, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 3), receiptOfRun("third", 1))
		if err != nil || third.Outcome != OrderCurrent {
			t.Fatalf("record the new current deployment: %s, %v", third.Outcome, err)
		}
		if prior, err := PreviousProductionDeploy(ctx, pool, third.Deploy); err != nil || prior.ID != 0 {
			t.Fatalf("an unproved observation returned preceding deploy %d, %v; want no proved predecessor", prior.ID, err)
		}
		proof := receiptOfRun("second", 1)
		proof.Adopts = &history.ID
		adopted, err := RecordReceiptDeploy(ctx, pool, broker, second, proof)
		if err != nil || adopted.Outcome != OrderSuperseded {
			t.Fatalf("record the late Apply of the preceding build: %s, %v", adopted.Outcome, err)
		}
		if prior, err := PreviousProductionDeploy(ctx, pool, third.Deploy); err != nil || prior.ID != history.ID {
			t.Fatalf("late Apply returned preceding deploy %d, %v; want %d", prior.ID, err, history.ID)
		}
	})
	t.Run("two same-clock deploys of the same commit do not identify the previous build", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		broker := events.NewBroker()
		admitReceipts(t, ctx, pool)
		first := routeDeploy("renderer", 1)
		if _, err := RecordReceiptDeploy(ctx, pool, broker, first, receiptOfRun("first", 1)); err != nil {
			t.Fatal(err)
		}
		tied := first
		tied.ConfigFingerprint = new("a different deployment configuration")
		ambiguous, err := RecordReceiptDeploy(ctx, pool, broker, tied, receiptOfRun("tied", 1))
		if err != nil || ambiguous.Outcome != OrderSameClock {
			t.Fatalf("record the same-clock deployment: %s, %v", ambiguous.Outcome, err)
		}
		third, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("renderer", 3), receiptOfRun("third", 1))
		if err != nil {
			t.Fatal(err)
		}
		if prior, err := PreviousProductionDeploy(ctx, pool, third.Deploy); err != nil || prior.ID != 0 {
			t.Fatalf("an ambiguous comparison returned preceding deploy %d, %v; want none", prior.ID, err)
		}
	})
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
	byPointer, err := pointedDeploy(ctx, pool, "acme/widgets", "renderer")
	if err != nil {
		t.Fatal(err)
	}
	byLatest, err := CurrentDeployByLatest(ctx, pool, "acme/widgets", "renderer")
	if err != nil {
		t.Fatal(err)
	}
	if byPointer != plantedID || byLatest.ID != plantedID {
		t.Fatalf("after the reconcile the readers answer %d and %d; want the planted row %d", byPointer, byLatest.ID, plantedID)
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
	listed, err := CurrentDeploys(ctx, pool, "acme/widgets")
	if err != nil || len(listed) != 2 || listed[0].ID != later.Deploy.ID || listed[1].ID != legacy.ID {
		t.Fatalf("the list of current deploys is %+v, %v; want renderer's current row %d, not the later tie %d, and worker's row %d",
			listed, err, later.Deploy.ID, inside.Deploy.ID, legacy.ID)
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
	if state := store.ReadSQLState(err); !state.Is(code) || state.PgError().ConstraintName != constraint {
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
	var inside int
	if err := tx.QueryRow(ctx, `select count(*) from deploys where repo = 'acme/widgets' and program = 'worker' and current`).Scan(&inside); err != nil {
		t.Fatal(err)
	}
	if inside != 1 {
		t.Fatalf("inside its transaction a refused pointDeploy left worker with %d current rows; want its row, untouched", inside)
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

// TestTheListOfCurrentDeploysRunsNoPerRowSubquery: the list of a repository's current deploys tests
// the switch once for the statement, before the switch and after it, so its plan holds no subquery
// that runs again for each stored row of the repository.
func TestTheListOfCurrentDeploysRunsNoPerRowSubquery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	plan := func() string {
		t.Helper()
		rows, err := pool.Query(ctx, `explain (costs off) `+currentDeploysOfRepository, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	if text := plan(); strings.Contains(text, "SubPlan") {
		t.Fatalf("before the switch the list runs a subquery for each row:\n%s", text)
	}
	admitReceipts(t, ctx, pool)
	if text := plan(); strings.Contains(text, "SubPlan") {
		t.Fatalf("after the switch the list runs a subquery for each row:\n%s", text)
	}
}

// TestTheMigrationMarksTheRowTodaysReaderPicks: over stored deploys, the up file marks current the
// greatest (deployed_at, id) of each pair, the row the release before it reads, with a tie on
// deployed_at and ids out of time order, and no other row.
func TestTheMigrationMarksTheRowTodaysReaderPicks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	script := func(direction string) string {
		t.Helper()
		text, err := fs.ReadFile(store.Migrations(), "migrations/"+deploysCurrentMigration+"."+direction+".sql")
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	if err := storetest.RunScript(ctx, pool, script("down")); err != nil {
		t.Fatalf("the down file before any switch: %v", err)
	}
	type pair struct{ repo, program string }
	type stored struct {
		id int64
		at time.Time
	}
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	held := map[pair][]stored{}
	for _, row := range []struct {
		pair
		minute int
	}{
		{pair{"acme/widgets", "renderer"}, 1}, {pair{"acme/widgets", "renderer"}, 3}, {pair{"acme/widgets", "renderer"}, 3},
		{pair{"acme/widgets", "renderer"}, 2}, {pair{"acme/widgets", "worker"}, 5},
		{pair{"acme/gadgets", "renderer"}, 9}, {pair{"acme/gadgets", "renderer"}, 4},
	} {
		at := base.Add(time.Duration(row.minute) * time.Minute)
		var id int64
		if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
			values ($1, $2, $3, $4, 'route', '', '{"kind":"system","id":"old-server"}'::jsonb, now()) returning id`,
			row.repo, row.program, fmt.Sprintf("%040d", row.minute), at).Scan(&id); err != nil {
			t.Fatal(err)
		}
		held[row.pair] = append(held[row.pair], stored{id, at})
	}
	if err := storetest.RunScript(ctx, pool, script("up")); err != nil {
		t.Fatalf("the up file over stored deploys: %v", err)
	}
	for key, rows := range held {
		want := rows[0]
		for _, row := range rows[1:] {
			if row.at.After(want.at) || row.at.Equal(want.at) && row.id > want.id {
				want = row
			}
		}
		marked, err := pool.Query(ctx, `select id from deploys where repo = $1 and program = $2 and current`, key.repo, key.program)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(marked, pgx.RowTo[int64])
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 || ids[0] != want.id {
			t.Errorf("%s %s: the up file marked %v current; want the greatest (deployed_at, id), row %d", key.repo, key.program, ids, want.id)
		}
	}
}

// TestTwoSwitchesThatOverlapWriteOneRow: on a deploys table with no row, where no writer lock orders
// two switches, a switch waits for another transaction's uncommitted switch row and then writes no
// row of its own.
func TestTwoSwitchesThatOverlapWriteOneRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if _, err := first.Exec(ctx, `insert into release_pass_receipts (pass, build) values ($1, 'build-a')`, DeployPointerSwitchPass); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := SwitchDeployPointer(ctx, pool, true, true, "build-b")
		second <- err
	}()
	waiting := func() bool {
		t.Helper()
		var waits bool
		if err := pool.QueryRow(ctx, `select exists (select from pg_locks where not granted and locktype = 'relation'
			and database = (select oid from pg_database where datname = current_database())
			and relation = 'release_pass_receipts'::regclass)`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	}
	deadline := time.Now().Add(30 * time.Second)
	for !waiting() {
		select {
		case err := <-second:
			t.Fatalf("the second switch ended (%v) while the first switch row was uncommitted; want it to wait for that row", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second switch neither waited for the first switch row nor ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second switch: %v", err)
	}
	rows, err := pool.Query(ctx, `select build from release_pass_receipts where pass = $1 order by build`, DeployPointerSwitchPass)
	if err != nil {
		t.Fatal(err)
	}
	builds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 || builds[0] != "build-a" {
		t.Fatalf("two overlapping switches left the switch rows %v; want build-a alone", builds)
	}
}

// TestAPairWithNoCurrentRowIsGivenItsLatestBeforeAWriteCompares: a pair that a server of the
// release before this one left with no current row after the switch has its greatest (deployed_at,
// id) marked current before a receipt is compared with it, so the adoption of that row is current
// and an earlier Apply does not move current backwards. A plain write at a pair that holds a
// receipt and no current row marks the greatest row too.
func TestAPairWithNoCurrentRowIsGivenItsLatestBeforeAWriteCompares(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	plant := func(program string, commit int) model.Deploy {
		t.Helper()
		deploy := routeDeploy(program, commit)
		deploy.RecordedBy = model.Actor{Kind: "system", ID: "old-server"}
		if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
			values ($1, $2, $3, $4, 'route', '', '{"kind":"system","id":"old-server"}'::jsonb, now()) returning id`,
			deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt).Scan(&deploy.ID); err != nil {
			t.Fatal(err)
		}
		return deploy
	}

	adoptable := plant("indexer", 5)
	receipt := receiptOfRun("adopt-unmarked", 1)
	receipt.Adopts = &adoptable.ID
	adopted, err := RecordReceiptDeploy(ctx, pool, broker, adoptable, receipt)
	if err != nil || adopted.Outcome != OrderCurrent || pointerOf(t, ctx, pool, "indexer") != adoptable.ID {
		t.Fatalf("the adoption of the one row of a pair with no current row answered %+v, %v and left the pointer at %d; want current and row %d",
			adopted, err, pointerOf(t, ctx, pool, "indexer"), adoptable.ID)
	}

	planted := plant("mapper", 8)
	earlier, err := RecordReceiptDeploy(ctx, pool, broker, routeDeploy("mapper", 6), receiptOfRun("before-the-planted-row", 1))
	if err != nil || earlier.Outcome != OrderUnresolved || pointerOf(t, ctx, pool, "mapper") != planted.ID {
		t.Fatalf("an Apply earlier than the one row of a pair with no current row answered %+v, %v and left the pointer at %d; want order_unresolved and row %d",
			earlier, err, pointerOf(t, ctx, pool, "mapper"), planted.ID)
	}

	// A server of the release before wrote the pair's latest row after the switch and left it with no
	// current row. A five-field post then compares with that row, as main compares with it: an earlier
	// post is refused and a repeat of its commit stores no row. Neither commits, so the pair still has
	// no current row for the next post.
	if _, err := pool.Exec(ctx, `update deploys set current = false where repo = 'acme/widgets' and program = 'mapper'`); err != nil {
		t.Fatal(err)
	}
	mapperRows := func() int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from deploys where repo = 'acme/widgets' and program = 'mapper'`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := mapperRows()
	var notNewest *DeployNotNewest
	if stored, created, err := RecordDeploy(ctx, pool, broker, routeDeploy("mapper", 7)); !errors.As(err, &notNewest) || notNewest.Current.ID != planted.ID {
		t.Fatalf("a plain post earlier than the latest row of a pair with no current row answered %+v, created %v, %v; want DeployNotNewest naming row %d",
			stored, created, err, planted.ID)
	}
	if stored, created, err := RecordDeploy(ctx, pool, broker, routeDeploy("mapper", 8)); err != nil || created || stored.ID != planted.ID {
		t.Fatalf("a repeat of the latest row's commit at a pair with no current row answered %+v, created %v, %v; want row %d and no new row",
			stored, created, err, planted.ID)
	}
	if rows := mapperRows(); rows != before {
		t.Fatalf("the refused post and the repeat left %d rows of mapper; want %d", rows, before)
	}
	if _, _, err := RecordDeploy(ctx, pool, broker, routeDeploy("mapper", 9)); err != nil {
		t.Fatal(err)
	}
	if rows := currentRowsOf(t, ctx, pool, "mapper"); rows != 1 || pointerOf(t, ctx, pool, "mapper") != planted.ID {
		t.Fatalf("a later plain write at a pair that holds a receipt and no current row left %d current rows and the pointer at %d; want row %d alone",
			rows, pointerOf(t, ctx, pool, "mapper"), planted.ID)
	}
}
