package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mainRouteDeployInsert = `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
		generation, image_digest, config_fingerprint, fanned_out_at)
	values ($1, $2, $3, $4, 'route', $5, $6, null, null, null, null) returning id`

func plantMainRouteDeploy(t *testing.T, ctx context.Context, pool *store.Pool, deploy displaymodel.Deploy) int64 {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := tx.QueryRow(ctx, mainRouteDeployInsert, deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL,
		`{"kind":"system","id":"old-build"}`).Scan(&id); err != nil {
		t.Fatalf("plant the old build's route insert: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func receiptFor(key string) ApplyReceipt {
	return ApplyReceipt{
		OriginRepositoryID: 1418087578, RunID: 101, RunAttempt: 1, RecordKey: key,
		ArchiveDigest: "sha256:" + strings.Repeat("0", 64),
	}
}

func appliedDeploy(program string, commit int, at time.Time) displaymodel.Deploy {
	deploy := routeDeploy(program, commit)
	deploy.DeployedAt = at
	return deploy
}

func recordApply(t *testing.T, ctx context.Context, pool *store.Pool, deploy displaymodel.Deploy, key string) StoredReceipt {
	t.Helper()
	stored, err := RecordReceiptDeploy(ctx, pool, events.NewBroker(), deploy, receiptFor(key))
	if err != nil || stored.Status != ReceiptStored || stored.Deploy.ID == 0 {
		t.Fatalf("record the Apply %s = %+v, %v; want a stored row", key, stored, err)
	}
	return stored
}

func pointedRow(t *testing.T, ctx context.Context, pool *store.Pool, program string) int64 {
	t.Helper()
	deploy, err := CurrentDeployByPointer(ctx, pool, deliveryRepo, program)
	if err != nil {
		t.Fatalf("read the pointer of %s: %v", program, err)
	}
	return deploy.ID
}

func latestRow(t *testing.T, ctx context.Context, pool *store.Pool, program string) int64 {
	t.Helper()
	deploy, err := CurrentDeployByLatest(ctx, pool, deliveryRepo, program)
	if err != nil {
		t.Fatalf("read the latest deploy of %s: %v", program, err)
	}
	return deploy.ID
}

func switchPointer(t *testing.T, ctx context.Context, pool *store.Pool) DeployPointerSwitch {
	t.Helper()
	done, err := SwitchDeployPointer(ctx, pool, true, true)
	if err != nil || !done.Switched {
		t.Fatalf("switch current reads to the pointer = %+v, %v; want switched", done, err)
	}
	return done
}

func TestTheSwitchAloneAdmitsReceiptsAndTurnsCurrentReadsToThePointer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	first, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
	if err != nil {
		t.Fatal(err)
	}
	tied := routeDeploy("renderer", 2)
	tied.DeployedAt = first.DeployedAt
	second, created, err := RecordDeploy(ctx, pool, events.NewBroker(), tied)
	if err != nil || !created {
		t.Fatalf("record a second renderer deploy at the first one's time = created %t, %v", created, err)
	}
	other, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("api", 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update deploy_current set deploy_id = $1 where repo = $2 and program = 'renderer'`, first.ID, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	today := func() map[string]int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `select distinct on (program) program, id from deploys
			where repo = $1 order by program, deployed_at desc, id desc`, deliveryRepo)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		selected := map[string]int64{}
		for rows.Next() {
			var program string
			var id int64
			if err := rows.Scan(&program, &id); err != nil {
				t.Fatal(err)
			}
			selected[program] = id
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return selected
	}
	current := func(want map[string]int64) {
		t.Helper()
		deploys, err := CurrentDeploys(ctx, pool, deliveryRepo)
		if err != nil {
			t.Fatal(err)
		}
		listed := map[string]int64{}
		for _, deploy := range deploys {
			listed[deploy.Program] = deploy.ID
		}
		if len(deploys) != len(want) || !maps.Equal(listed, want) {
			t.Fatalf("CurrentDeploys = %v, want %v", listed, want)
		}
		for program, id := range want {
			if one, err := currentDeploy(ctx, pool, deliveryRepo, program); err != nil || one.ID != id {
				t.Fatalf("currentDeploy of %s = %d, %v; want %d", program, one.ID, err, id)
			}
		}
	}
	counts := func() (deploys, receipts, written int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select (select count(*) from deploys), (select count(*) from deploy_receipts),
			(select count(*) from events where type = $1)`, DeployWrittenEventType).Scan(&deploys, &receipts, &written); err != nil {
			t.Fatal(err)
		}
		return deploys, receipts, written
	}

	if selected := today(); !maps.Equal(selected, map[string]int64{"renderer": second.ID, "api": other.ID}) {
		t.Fatalf("today's selection = %v; want renderer %d and api %d", selected, second.ID, other.ID)
	}
	current(today())
	deploys, receipts, written := counts()
	if written == 0 {
		t.Fatal("no deploy.written event was appended for the route writes, so a refused receipt's events cannot be seen")
	}
	refused, err := RecordReceiptDeploy(ctx, pool, events.NewBroker(), appliedDeploy("renderer", 4, first.DeployedAt.Add(time.Hour)), receiptFor("before-the-switch"))
	if !errors.Is(err, ErrDeployReceiptsNotAdmitted) {
		t.Fatalf("a receipt before the switch = %+v, %v; want ErrDeployReceiptsNotAdmitted", refused, err)
	}
	if afterDeploys, afterReceipts, afterWritten := counts(); afterDeploys != deploys || afterReceipts != receipts || afterWritten != written {
		t.Fatalf("a refused receipt left %d deploys, %d receipts and %d deploy.written; want %d, %d and %d",
			afterDeploys, afterReceipts, afterWritten, deploys, receipts, written)
	}
	current(today())

	switchPointer(t, ctx, pool)
	if switched, err := DeployPointerSwitched(ctx, pool); err != nil || !switched {
		t.Fatalf("DeployPointerSwitched after the switch = %t, %v; want true", switched, err)
	}
	held := recordApply(t, ctx, pool, appliedDeploy("renderer", 5, second.DeployedAt), "at-the-incumbents-time")
	if held.Outcome != OrderUnresolved {
		t.Fatalf("a receipt at the unreceipted incumbent's time answered %s, want %s", held.Outcome, OrderUnresolved)
	}
	if selected := today(); selected["renderer"] != held.Deploy.ID {
		t.Fatalf("today's selection of renderer = %d; want the receipt's row %d, the greatest (deployed_at, id)", selected["renderer"], held.Deploy.ID)
	}
	current(map[string]int64{"renderer": second.ID, "api": other.ID})
	promoted := recordApply(t, ctx, pool, appliedDeploy("renderer", 6, second.DeployedAt.Add(time.Minute)), "after-the-incumbent")
	if promoted.Outcome != OrderCurrent {
		t.Fatalf("a later receipt answered %s, want %s", promoted.Outcome, OrderCurrent)
	}
	current(map[string]int64{"renderer": promoted.Deploy.ID, "api": other.ID})
	if _, receipts, _ := counts(); receipts != 2 {
		t.Fatalf("%d receipts stored after the switch, want 2", receipts)
	}
}

func TestTheSwitchReconcilesAnOldBuildsWriteOrIsRefusedWithoutAWrite(t *testing.T) {
	t.Parallel()
	t.Run("planted", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		filled, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("api", 2)); err != nil {
			t.Fatal(err)
		}
		planted := plantMainRouteDeploy(t, ctx, pool, routeDeploy("renderer", 3))
		if pointer, latest := pointedRow(t, ctx, pool, "renderer"), latestRow(t, ctx, pool, "renderer"); pointer != filled.ID || latest != planted {
			t.Fatalf("after the old build's write the pointer is %d and the latest row %d; want %d and %d", pointer, latest, filled.ID, planted)
		}
		want := []DeployPointerDisagreement{{Repo: deliveryRepo, Program: "renderer", Pointer: filled.ID, Latest: planted}}

		checked, err := SwitchDeployPointer(ctx, pool, false, true)
		var refused *DeployPointerNotReconciled
		if !errors.As(err, &refused) || !slices.Equal(refused.Disagreements, want) || checked.Switched || len(checked.Reconciled) != 0 {
			t.Fatalf("the switch without reconciliation = %+v, %v; want refused, naming %v", checked, err, want)
		}
		if switched, err := DeployPointerSwitched(ctx, pool); err != nil || switched {
			t.Fatalf("DeployPointerSwitched after the refusal = %t, %v; want false", switched, err)
		}
		if pointer := pointedRow(t, ctx, pool, "renderer"); pointer != filled.ID {
			t.Fatalf("the refused switch moved the pointer to %d, want %d", pointer, filled.ID)
		}

		done, err := SwitchDeployPointer(ctx, pool, true, true)
		if err != nil || !done.Switched || done.Pairs != 2 || !slices.Equal(done.Reconciled, want) {
			t.Fatalf("the switch with reconciliation = %+v, %v; want switched over 2 pairs, reconciling %v", done, err, want)
		}
		for name, read := range map[string]func(context.Context, store.Queryer, string, string) (displaymodel.Deploy, error){
			"CurrentDeployByPointer": CurrentDeployByPointer, "CurrentDeployByLatest": CurrentDeployByLatest, "currentDeploy": currentDeploy,
		} {
			if got, err := read(ctx, pool, deliveryRepo, "renderer"); err != nil || got.ID != planted {
				t.Fatalf("%s of renderer after the switch = %d, %v; want the planted row %d", name, got.ID, err, planted)
			}
		}
	})
	t.Run("nothing planted", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		for index, program := range []string{"renderer", "renderer", "api"} {
			if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy(program, index+1)); err != nil {
				t.Fatal(err)
			}
		}
		done, err := SwitchDeployPointer(ctx, pool, true, true)
		if err != nil || !done.Switched || done.Pairs != 2 || len(done.Reconciled) != 0 {
			t.Fatalf("the switch with nothing planted = %+v, %v; want switched over 2 pairs, reconciling none", done, err)
		}
	})
}

func TestADeliveryRerunThatMovesTheCurrentRowBehindItsRunnerUpPointsAtTheRunnerUpAndSaysSo(t *testing.T) {
	t.Parallel()
	for _, switched := range []bool{false, true} {
		t.Run(fmt.Sprintf("switched %t", switched), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeliveryProject(t, ctx, pool)
			base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			for _, id := range []int64{100, 200} {
				seedDeployRun(t, ctx, pool, id, base, base.Add(time.Duration(id/100)*time.Hour), DeliveryJobConclusionSuccess)
			}
			pass := func(want int) {
				t.Helper()
				if got, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || got != want {
					t.Fatalf("record production deploys = %d, %v, want %d", got, err, want)
				}
			}
			row := func(runID int64) displaymodel.Deploy {
				t.Helper()
				deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where source = 'delivery_run' and run_id = $1`, runID))
				if err != nil {
					t.Fatalf("read the deploy of run %d: %v", runID, err)
				}
				return deploy
			}
			type selection struct {
				id      int64
				current string
			}
			selections := func() []selection {
				t.Helper()
				rows, err := pool.Query(ctx, `select (payload->>'id')::bigint, coalesce(payload->>'current', 'absent')
					from events where type = $1 order by id`, DeployWrittenEventType)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got []selection
				for rows.Next() {
					var one selection
					if err := rows.Scan(&one.id, &one.current); err != nil {
						t.Fatal(err)
					}
					got = append(got, one)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return got
			}

			pass(2)
			runnerUp, moving := row(100), row(200)
			if switched {
				switchPointer(t, ctx, pool)
			}
			if pointer, latest := pointedRow(t, ctx, pool, "delivery"), latestRow(t, ctx, pool, "delivery"); pointer != moving.ID || latest != moving.ID {
				t.Fatalf("after the first pass the pointer is %d and the latest row %d; want run 200's row %d", pointer, latest, moving.ID)
			}
			if got, want := selections(), []selection{{runnerUp.ID, "false"}, {moving.ID, "true"}}; !slices.Equal(got, want) {
				t.Fatalf("the first pass's deploy.written = %v, want %v", got, want)
			}

			seedDeployRunAttempt(t, ctx, pool, 200, new(2), base, base.Add(30*time.Minute), DeliveryJobConclusionSuccess)
			if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where repo = $2 and run_id = 200`, fmt.Sprintf("%040d", 250), deliveryRepo); err != nil {
				t.Fatal(err)
			}
			pass(1)
			moved := row(200)
			if moved.ID != moving.ID || !moved.DeployedAt.Equal(base.Add(30*time.Minute)) || !moved.DeployedAt.Before(runnerUp.DeployedAt) {
				t.Fatalf("the rerun left run 200's row as %+v; want row %d moved to %s, behind run 100's %s", moved, moving.ID, base.Add(30*time.Minute), runnerUp.DeployedAt)
			}
			if pointer, latest := pointedRow(t, ctx, pool, "delivery"), latestRow(t, ctx, pool, "delivery"); pointer != runnerUp.ID || latest != runnerUp.ID {
				t.Fatalf("after the rerun the pointer is %d and the latest row %d; want run 100's row %d", pointer, latest, runnerUp.ID)
			}
			if deploys, err := CurrentDeploys(ctx, pool, deliveryRepo); err != nil || len(deploys) != 1 || deploys[0].ID != runnerUp.ID {
				t.Fatalf("current deploys after the rerun = %+v, %v; want run 100's row %d", deploys, err, runnerUp.ID)
			}
			want := []selection{{runnerUp.ID, "false"}, {moving.ID, "true"}, {moving.ID, "false"}, {runnerUp.ID, "true"}}
			if got := selections(); !slices.Equal(got, want) {
				t.Fatalf("deploy.written after the rerun = %v, want %v: the moved row not current, then the runner-up current", got, want)
			}
		})
	}
}

func TestAReceiptPromotesOnlyALaterProvedApplyCompletion(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	legacy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), appliedDeploy("api", 10, at))
	if err != nil {
		t.Fatal(err)
	}
	switchPointer(t, ctx, pool)
	apply := func(program string, commit int, completed time.Time, key string, want OrderOutcome, current func(StoredReceipt) int64) StoredReceipt {
		t.Helper()
		stored := recordApply(t, ctx, pool, appliedDeploy(program, commit, completed), key)
		if stored.Outcome != want || stored.Deploy.OrderOutcome != string(want) {
			t.Fatalf("the Apply %s answered %s (row says %q), want %s", key, stored.Outcome, stored.Deploy.OrderOutcome, want)
		}
		keyed, found, err := KeyedDeploy(ctx, pool, deliveryRepo, program, receiptFor(key))
		if err != nil || !found || keyed.ID != stored.Deploy.ID || keyed.OrderOutcome != string(want) {
			t.Fatalf("the keyed read of %s = row %d %q, found %t, %v; want row %d %s", key, keyed.ID, keyed.OrderOutcome, found, err, stored.Deploy.ID, want)
		}
		wantCurrent := current(stored)
		if pointer := pointedRow(t, ctx, pool, program); pointer != wantCurrent {
			t.Fatalf("after the Apply %s the pointer of %s is %d, want %d", key, program, pointer, wantCurrent)
		}
		if read, err := currentDeploy(ctx, pool, deliveryRepo, program); err != nil || read.ID != wantCurrent {
			t.Fatalf("after the Apply %s currentDeploy of %s is %d, %v; want %d", key, program, read.ID, err, wantCurrent)
		}
		return stored
	}
	itself := func(stored StoredReceipt) int64 { return stored.Deploy.ID }
	held := func(id int64) func(StoredReceipt) int64 { return func(StoredReceipt) int64 { return id } }

	apply("renderer", 1, at, "empty-pair", OrderCurrent, itself)
	later := apply("renderer", 2, at.Add(time.Second), "later", OrderCurrent, itself)
	apply("renderer", 3, at, "earlier", OrderSuperseded, held(later.Deploy.ID))
	apply("renderer", 4, at.Add(time.Second), "equal", OrderSameClock, held(later.Deploy.ID))
	apply("renderer", 5, at.Add(time.Second+time.Millisecond), "a-millisecond-later", OrderCurrent, itself)

	apply("api", 11, at.Add(-time.Second), "before-the-legacy-row", OrderUnresolved, held(legacy.ID))
	apply("api", 12, at, "at-the-legacy-row", OrderUnresolved, held(legacy.ID))
	apply("api", 13, at.Add(time.Second), "after-the-legacy-row", OrderCurrent, itself)
}

func TestOnlyThePromotingReceiptRowOwesFanOut(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedLiveCheck(t, ctx, pool, 950, "renderer")
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	legacy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), appliedDeploy("renderer", 10, at))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	switchPointer(t, ctx, pool)
	recorded := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select payload->>'commit' from events where type = 'deploy.recorded' and issue_key = $1 order by id`, issue)
		if err != nil {
			t.Fatal(err)
		}
		commits, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return commits
	}
	if got := recorded(); !slices.Equal(got, []string{legacy.Commit}) {
		t.Fatalf("deploy.recorded before the receipts = %v, want the legacy row's %s alone", got, legacy.Commit)
	}

	unresolved := recordApply(t, ctx, pool, appliedDeploy("renderer", 11, at.Add(-time.Second)), "before-the-legacy-row")
	promoted := recordApply(t, ctx, pool, appliedDeploy("renderer", 12, at.Add(time.Second)), "promoted")
	sameClock := recordApply(t, ctx, pool, appliedDeploy("renderer", 13, at.Add(time.Second)), "same-clock")
	superseded := recordApply(t, ctx, pool, appliedDeploy("renderer", 14, at), "superseded")
	for _, row := range []struct {
		stored StoredReceipt
		want   OrderOutcome
		owes   bool
	}{
		{unresolved, OrderUnresolved, false}, {promoted, OrderCurrent, true}, {sameClock, OrderSameClock, false}, {superseded, OrderSuperseded, false},
	} {
		var owes bool
		if err := pool.QueryRow(ctx, `select fanned_out_at is null from deploys where id = $1`, row.stored.Deploy.ID).Scan(&owes); err != nil {
			t.Fatal(err)
		}
		if row.stored.Outcome != row.want || owes != row.owes {
			t.Fatalf("the %s row %d owes fan-out %t, want %t (outcome %s)", row.want, row.stored.Deploy.ID, owes, row.owes, row.stored.Outcome)
		}
	}
	if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	if got, want := recorded(), []string{legacy.Commit, promoted.Deploy.Commit}; !slices.Equal(got, want) {
		t.Fatalf("deploy.recorded after the receipts = %v, want %v: the promoting row alone", got, want)
	}
}
