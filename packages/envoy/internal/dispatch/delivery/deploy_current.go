package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployPointerSwitched = `exists (select from deploy_current_switch)`

const latestDeployOfPair = `(select latest.id from deploys latest
	where latest.repo = $1 and latest.program = $2 order by latest.deployed_at desc, latest.id desc limit 1)`

const currentDeployOfPair = `case when ` + deployPointerSwitched + `
	then (select pointer.deploy_id from deploy_current pointer where pointer.repo = $1 and pointer.program = $2)
	else ` + latestDeployOfPair + ` end`

const currentDeploysOfRepository = `select ` + deployColumns + ` from deploys one
	where one.repo = $1 and case when ` + deployPointerSwitched + `
		then exists (select from deploy_current pointer
			where pointer.repo = one.repo and pointer.program = one.program and pointer.deploy_id = one.id)
		else one.id = (select latest.id from deploys latest
			where latest.repo = one.repo and latest.program = one.program
			order by latest.deployed_at desc, latest.id desc limit 1) end
	order by one.program`

// DeployPointerSwitched reports whether current is read from deploy_current and receipts are
// admitted: the one switch an operator throws, for every server at once, after the pointer agrees
// with the greatest (deployed_at, id) of every pair (SwitchDeployPointer).
func DeployPointerSwitched(ctx context.Context, q store.Queryer) (bool, error) {
	var switched bool
	err := q.QueryRow(ctx, `select `+deployPointerSwitched).Scan(&switched)
	return switched, err
}

func pairHoldsReceipt(ctx context.Context, q store.Queryer, repo, program string) (bool, error) {
	var holds bool
	err := q.QueryRow(ctx, `select exists (select from deploy_receipts where repo = $1 and program = $2)`, repo, program).Scan(&holds)
	return holds, err
}

func pointedDeploy(ctx context.Context, q store.Queryer, repo, program string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `select deploy_id from deploy_current where repo = $1 and program = $2`, repo, program).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func pointDeploy(ctx context.Context, tx pgx.Tx, repo, program string, id int64) error {
	_, err := tx.Exec(ctx, `insert into deploy_current (repo, program, deploy_id) values ($1, $2, $3)
		on conflict (repo, program) do update set deploy_id = excluded.deploy_id`, repo, program, id)
	return err
}

func keepDeployPointer(ctx context.Context, tx pgx.Tx, repo, program string) (int64, error) {
	holds, err := pairHoldsReceipt(ctx, tx, repo, program)
	if err != nil || holds {
		if err != nil {
			return 0, err
		}
		return pointedDeploy(ctx, tx, repo, program)
	}
	var latest int64
	if err := tx.QueryRow(ctx, `select `+latestDeployOfPair, repo, program).Scan(&latest); err != nil {
		return 0, err
	}
	return latest, pointDeploy(ctx, tx, repo, program, latest)
}

func keepRouteDeployPointer(ctx context.Context, tx pgx.Tx, deploy displaymodel.Deploy) (bool, error) {
	pointer, err := keepDeployPointer(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return false, err
	}
	return pointer == deploy.ID, nil
}

// KeepDeployPointer recomputes one pair's pointer under that pair's writer lock. A writer that
// inserts deploys outside RecordDeploy and RecordProductionDeploys calls it, so its rows can be
// current once the pointer serves.
func KeepDeployPointer(ctx context.Context, pool *store.Pool, repo, program string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDeployProgram(ctx, tx, repo, program); err != nil {
		return err
	}
	if _, err := keepDeployPointer(ctx, tx, repo, program); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeployPointerDisagreement is a pair whose stored pointer names another row than the greatest
// (deployed_at, id) of its deploys, the row the release before the switch reads as current.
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

// SwitchDeployPointer turns current reads to deploy_current and admits receipts, for every server
// at once, in one transaction that holds every repository's deploy writer lock exclusively, so no
// write of either release commits between the check and the switch. With reconcile it first sets
// each pair's pointer to the pair's greatest (deployed_at, id), which corrects a row that a server
// of the release before wrote after the migration filled the pointer; without it, it only checks.
// It refuses, writing nothing, while any pair disagrees. Before the switch no pair holds a receipt,
// so both readers name the same row exactly when the pointer is the pair's latest row. With
// switch false it reconciles or checks and leaves the reads as they are.
func SwitchDeployPointer(ctx context.Context, pool *store.Pool, reconcile, switchReads bool) (DeployPointerSwitch, error) {
	return everyDeployPointer(ctx, pool, reconcile, switchReads, false)
}

// RollbackDeployPointer compares, and with reconcile sets, the pointer of every pair, the pairs
// that hold a receipt included, against the greatest (deployed_at, id). That is the row a build
// before the switch reads as current, so after it reports every pair agreeing, dropping the
// receipt tables (20261229064715_deploy_receipts.down.sql) leaves each pair's current build where
// it is. The switch's own comparison leaves a receipt-holding pair out, because a receipt moves
// the pointer only with a later Apply completion and the pair's greatest row may be history.
func RollbackDeployPointer(ctx context.Context, pool *store.Pool, reconcile bool) (DeployPointerSwitch, error) {
	return everyDeployPointer(ctx, pool, reconcile, false, true)
}

func everyDeployPointer(ctx context.Context, pool *store.Pool, reconcile, switchReads, receiptPairs bool) (DeployPointerSwitch, error) {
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
	disagree, pairs, err := deployPointerDisagreements(ctx, tx, receiptPairs)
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
		if disagree, _, err = deployPointerDisagreements(ctx, tx, receiptPairs); err != nil {
			return done, err
		}
	}
	if len(disagree) > 0 {
		return DeployPointerSwitch{Pairs: pairs}, &DeployPointerNotReconciled{Disagreements: disagree}
	}
	if switchReads {
		if _, err := tx.Exec(ctx, `insert into deploy_current_switch default values on conflict do nothing`); err != nil {
			return done, err
		}
		done.Switched = true
	}
	return done, tx.Commit(ctx)
}

func deployPointerDisagreements(ctx context.Context, q store.Queryer, receiptPairs bool) ([]DeployPointerDisagreement, int, error) {
	receiptClause := `where not exists (select from deploy_receipts receipt where receipt.repo = latest.repo and receipt.program = latest.program)`
	if receiptPairs {
		receiptClause = ""
	}
	rows, err := q.Query(ctx, `select latest.repo, latest.program, coalesce(pointer.deploy_id, 0), latest.id
		from (select distinct on (repo, program) repo, program, id from deploys
			order by repo, program, deployed_at desc, id desc) latest
		left join deploy_current pointer on pointer.repo = latest.repo and pointer.program = latest.program
		`+receiptClause+`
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

// CurrentDeployByPointer and CurrentDeployByLatest are the two readers a cutover compares: the
// pointer, and the greatest (deployed_at, id) the release before the switch reads. A row of a pair
// that holds a same_clock or order_unresolved receipt row can be the second and not the first.
func CurrentDeployByPointer(ctx context.Context, q store.Queryer, repo, program string) (displaymodel.Deploy, error) {
	return scanCurrent(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where id = (select deploy_id from deploy_current where repo = $1 and program = $2)`, repo, program))
}

// CurrentDeployByLatest reads the greatest (deployed_at, id) of a pair: today's selection, which no
// build after the switch serves.
func CurrentDeployByLatest(ctx context.Context, q store.Queryer, repo, program string) (displaymodel.Deploy, error) {
	return scanCurrent(q.QueryRow(ctx, `select `+deployColumns+` from deploys where id = `+latestDeployOfPair, repo, program))
}

func scanCurrent(row pgx.Row) (displaymodel.Deploy, error) {
	deploy, err := scanDeploy(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.Deploy{}, nil
	}
	return deploy, err
}
