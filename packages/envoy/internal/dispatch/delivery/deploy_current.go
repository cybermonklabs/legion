package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeployPointerSwitchPass is the pass of release_pass_receipts whose one row records that an
// operator switched the current reads to deploys.current and admitted receipts, for every server at
// once, and by which build (SwitchDeployPointer).
const DeployPointerSwitchPass = "deploy-pointer-switch"

const deployPointerSwitched = `exists (select from release_pass_receipts where pass = '` + DeployPointerSwitchPass + `')`

const latestDeployOfPair = `(select latest.id from deploys latest
	where latest.repo = $1 and latest.program = $2 order by latest.deployed_at desc, latest.id desc limit 1)`

const currentDeployOfPair = `case when ` + deployPointerSwitched + `
	then (select pointer.id from deploys pointer where pointer.repo = $1 and pointer.program = $2 and pointer.current)
	else ` + latestDeployOfPair + ` end`

const currentDeploysOfRepository = `select ` + deployColumns + ` from deploys
	where repo = $1 and current and ` + deployPointerSwitched + `
	union all
	(select distinct on (program) ` + deployColumns + ` from deploys
	where repo = $1 and not ` + deployPointerSwitched + `
	order by program, deployed_at desc, id desc)
	order by program`

// PreviousProductionDeploy first finds the intervening observation, then proves its order.
// Skipping an unproved observation could use a pass from two builds back.
// Route writes that did not move the pointer complete fan-out in the recording transaction.
// Legacy writes may share that stamp; they are still ordered when every receipt was inserted later.
func PreviousProductionDeploy(ctx context.Context, q store.Queryer, current model.Deploy) (model.Deploy, error) {
	return scanCurrent(q.QueryRow(ctx, `select `+deployColumns+` from deploys d
		where d.id = (
			select prior.id from deploys prior
			where prior.repo = $1 and prior.program = $2 and prior.id <> $4 and prior.deployed_at <= $3
			order by prior.deployed_at desc, prior.id desc limit 1
		)
		and (
			d.source = 'delivery_run' or d.order_outcome in ('current', 'superseded') or
			((d.receipt_stored_at is null or d.receipt_stored_at <> d.recorded_at)
				and (d.fanned_out_at is distinct from d.recorded_at or not exists (
					select from deploys receipt where receipt.repo = d.repo and receipt.program = d.program
						and receipt.receipt_stored_at is not null
						and (receipt.id < d.id or receipt.receipt_stored_at <> receipt.recorded_at))))
		)
		and not exists (select from deploys tied where tied.repo = d.repo and tied.program = d.program
			and tied.deployed_at = d.deployed_at and tied.id <> d.id)`,
		current.Repo, current.Program, current.DeployedAt, current.ID))
}

// DeployPointerSwitched reports whether current is read from deploys.current and receipts are
// admitted: the one switch an operator throws, for every server at once, after the current row of
// every pair agrees with its greatest (deployed_at, id) (SwitchDeployPointer).
func DeployPointerSwitched(ctx context.Context, q store.Queryer) (bool, error) {
	var switched bool
	err := q.QueryRow(ctx, `select `+deployPointerSwitched).Scan(&switched)
	return switched, err
}

func pairHoldsReceipt(ctx context.Context, q store.Queryer, repo, program string) (bool, error) {
	var holds bool
	err := q.QueryRow(ctx, `select exists (select from deploys
		where repo = $1 and program = $2 and receipt_run_id is not null)`, repo, program).Scan(&holds)
	return holds, err
}

func pointedDeploy(ctx context.Context, q store.Queryer, repo, program string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `select id from deploys where repo = $1 and program = $2 and current`, repo, program).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func pointDeploy(ctx context.Context, tx pgx.Tx, repo, program string, id int64) error {
	var ofPair bool
	if err := tx.QueryRow(ctx, `select exists (select from deploys where id = $1 and repo = $2 and program = $3)`,
		id, repo, program).Scan(&ofPair); err != nil {
		return err
	}
	if !ofPair {
		return fmt.Errorf("deploy %d is no row of %s %s", id, repo, program)
	}
	if _, err := tx.Exec(ctx, `update deploys set current = false
		where repo = $1 and program = $2 and current and id <> $3`, repo, program, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update deploys set current = true
		where repo = $1 and program = $2 and id = $3 and not current`, repo, program, id)
	return err
}

func keepDeployPointer(ctx context.Context, tx pgx.Tx, repo, program string) (int64, error) {
	holds, err := pairHoldsReceipt(ctx, tx, repo, program)
	if err != nil {
		return 0, err
	}
	if holds {
		if pointed, err := pointedDeploy(ctx, tx, repo, program); err != nil || pointed != 0 {
			return pointed, err
		}
	}
	return pointLatestDeploy(ctx, tx, repo, program)
}

func pointLatestDeploy(ctx context.Context, tx pgx.Tx, repo, program string) (int64, error) {
	var latest *int64
	if err := tx.QueryRow(ctx, `select `+latestDeployOfPair, repo, program).Scan(&latest); err != nil {
		return 0, err
	}
	if latest == nil {
		return 0, nil
	}
	return *latest, pointDeploy(ctx, tx, repo, program, *latest)
}

func keepRouteDeployPointer(ctx context.Context, tx pgx.Tx, deploy model.Deploy) (bool, error) {
	pointer, err := keepDeployPointer(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return false, err
	}
	return pointer == deploy.ID, nil
}

// DeployPointerDisagreement is a pair whose current row, Pointer, is another row than the greatest
// (deployed_at, id) of its deploys, the row the release before the switch reads as current. Pointer
// is 0 where no row of the pair is current.
type DeployPointerDisagreement struct {
	Repo    string
	Program string
	Pointer int64
	Latest  int64
}

func (d DeployPointerDisagreement) String() string {
	return fmt.Sprintf("%s %s: pointer %d, latest %d", d.Repo, d.Program, d.Pointer, d.Latest)
}

// DeployPointerNotReconciled refuses the switch while a pair's pointer disagrees with the row the
// release before the switch reads as current.
type DeployPointerNotReconciled struct {
	Disagreements []DeployPointerDisagreement
}

func (e *DeployPointerNotReconciled) Error() string {
	return fmt.Sprintf("%d pairs' pointers disagree with their latest deploy; the first is %s", len(e.Disagreements), e.Disagreements[0])
}

// DeployPointerSwitch is what a switch or a check did.
type DeployPointerSwitch struct {
	Pairs      int
	Reconciled []DeployPointerDisagreement
	Switched   bool
}

// SwitchDeployPointer turns current reads to deploys.current and admits receipts, for every server
// at once, in one transaction that holds every repository's deploy writer lock exclusively, so no
// write of either release commits between the check and the switch. With reconcile it first makes
// each pair's greatest (deployed_at, id) its current row, which corrects a row that a server of the
// release before wrote after the migration set current; without it, it only checks. It refuses,
// writing nothing, while any pair disagrees. Before the switch no pair holds a receipt, so both
// readers name the same row exactly when the pair's current row is its latest row. The switch is
// the one row of release_pass_receipts under DeployPointerSwitchPass, which names build, the build
// that threw it; a later switch keeps that row. The switch locks release_pass_receipts against
// other writers before it writes that row, so two switches that overlap write one row, even where
// deploys holds no row and so no writer lock orders them. With switch false it reconciles or
// checks and leaves the reads as they are.
func SwitchDeployPointer(ctx context.Context, pool *store.Pool, reconcile, switchReads bool, build string) (DeployPointerSwitch, error) {
	var done DeployPointerSwitch
	tx, err := pool.Begin(ctx)
	if err != nil {
		return done, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select distinct repo from deploys`)
	if err != nil {
		return done, err
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return done, err
	}
	slices.Sort(repos)
	for _, repo := range repos {
		if err := LockCheckedDeploys(ctx, tx, repo, nil); err != nil {
			return done, err
		}
	}
	disagree, pairs, err := deployPointerDisagreements(ctx, tx)
	if err != nil {
		return done, err
	}
	var held int
	if err := tx.QueryRow(ctx, `select count(distinct repo) from deploys`).Scan(&held); err != nil {
		return done, err
	}
	if held != len(repos) {
		return DeployPointerSwitch{Pairs: pairs}, fmt.Errorf(
			"%d repositories hold a deploy and this run locked %d: a write of another build gave a repository its first deploy while this ran; run it again",
			held, len(repos))
	}
	done.Pairs = pairs
	if reconcile {
		for _, pair := range disagree {
			if err := pointDeploy(ctx, tx, pair.Repo, pair.Program, pair.Latest); err != nil {
				return done, err
			}
		}
		done.Reconciled = disagree
		if disagree, _, err = deployPointerDisagreements(ctx, tx); err != nil {
			return done, err
		}
	}
	if len(disagree) > 0 {
		return DeployPointerSwitch{Pairs: pairs}, &DeployPointerNotReconciled{Disagreements: disagree}
	}
	if switchReads {
		if err := store.ExecLockWait(ctx, tx, `lock table release_pass_receipts in share row exclusive mode`); err != nil {
			return done, err
		}
		if _, err := tx.Exec(ctx, `insert into release_pass_receipts (pass, build) select $1, $2
			where not exists (select from release_pass_receipts where pass = $1)`, DeployPointerSwitchPass, build); err != nil {
			return done, err
		}
		done.Switched = true
	}
	return done, tx.Commit(ctx)
}

func deployPointerDisagreements(ctx context.Context, q store.Queryer) ([]DeployPointerDisagreement, int, error) {
	rows, err := q.Query(ctx, `select latest.repo, latest.program, coalesce(pointer.id, 0), latest.id
		from (select distinct on (repo, program) repo, program, id from deploys
			order by repo, program, deployed_at desc, id desc) latest
		left join deploys pointer on pointer.repo = latest.repo and pointer.program = latest.program and pointer.current
		where not exists (select from deploys receipt
			where receipt.repo = latest.repo and receipt.program = latest.program and receipt.receipt_run_id is not null)
		order by latest.repo, latest.program`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var disagree []DeployPointerDisagreement
	pairs := 0
	for rows.Next() {
		var pair DeployPointerDisagreement
		if err := rows.Scan(&pair.Repo, &pair.Program, &pair.Pointer, &pair.Latest); err != nil {
			return nil, 0, err
		}
		pairs++
		if pair.Pointer != pair.Latest {
			disagree = append(disagree, pair)
		}
	}
	return disagree, pairs, rows.Err()
}

// CurrentDeployByLatest reads the greatest (deployed_at, id) of a pair, the row that the release before the switch reads
// as current. A row of a pair that holds a same_clock or order_unresolved receipt row can be this one and not the row
// that deploys.current names.
func CurrentDeployByLatest(ctx context.Context, q store.Queryer, repo, program string) (model.Deploy, error) {
	return scanCurrent(q.QueryRow(ctx, `select `+deployColumns+` from deploys where id = `+latestDeployOfPair, repo, program))
}

func scanCurrent(row pgx.Row) (model.Deploy, error) {
	deploy, err := scanDeploy(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Deploy{}, nil
	}
	return deploy, err
}
