package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

// scanDeploy reads one row of deployColumns, and of each column after them into extra.
func scanDeploy(row pgx.Row, extra ...any) (displaymodel.Deploy, error) {
	var deploy displaymodel.Deploy
	var actor []byte
	if err := row.Scan(append([]any{&deploy.ID, &deploy.Repo, &deploy.Program, &deploy.Commit, &deploy.DeployedAt,
		&deploy.Source, &deploy.RunID, &deploy.RunAttempt, &deploy.URL, &deploy.RecordedAt, &actor,
		&deploy.Generation, &deploy.ImageDigest, &deploy.ConfigFingerprint}, extra...)...); err != nil {
		return displaymodel.Deploy{}, err
	}
	if err := json.Unmarshal(actor, &deploy.RecordedBy); err != nil {
		return displaymodel.Deploy{}, err
	}
	return deploy, nil
}

func CurrentDeploys(ctx context.Context, q store.Queryer, repo string) ([]displaymodel.Deploy, error) {
	rows, err := q.Query(ctx, `select distinct on (program) `+deployColumns+` from deploys
		where repo = $1 order by program, deployed_at desc, id desc`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deploys := []displaymodel.Deploy{}
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, deploy)
	}
	return deploys, rows.Err()
}

func currentDeploy(ctx context.Context, q store.Queryer, repo, program string) (displaymodel.Deploy, error) {
	deploy, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where repo = $1 and program = $2 order by deployed_at desc, id desc limit 1`, repo, program))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.Deploy{}, nil
	}
	return deploy, err
}

// DeployNotNewest refuses a deploy older than its program's current one: a deployed_at before the
// current deploy's, or, for a deploy that names a generation, a generation below the newest the
// program has recorded (NewestGeneration).
type DeployNotNewest struct {
	Current          displaymodel.Deploy
	NewestGeneration *int64
}

func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

// deployProgramKey is the lock that orders the deploy writes of one program of repo. Two programs
// of one repository record their deploys side by side. A deploy write waits for it before its
// transaction begins (store.Pool.BeginHolding), in session-level tries on the connection that then
// runs the transaction, and the transaction takes it again at once (lockDeployProgram), as the
// build before this one takes it inside its transaction, so a deploy write of either build waits
// for the other's.
func deployProgramKey(repo, program string) store.AdvisoryKey {
	const lock = `hashtextextended('deploy:' || $1 || ':' || $2, 0)`
	return store.AdvisoryKey{
		What:    "the deploys of " + program + " of " + repo,
		Session: `select pg_advisory_lock(` + lock + `)`,
		Xact:    `select pg_advisory_xact_lock(` + lock + `)`,
		Unlock:  `select pg_advisory_unlock(` + lock + `)`,
		Args:    []any{repo, program},
	}
}

// lockDeployProgram takes, for the rest of tx, the program lock of repo's program
// (deployProgramKey).
func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	key := deployProgramKey(repo, program)
	_, err := tx.Exec(ctx, key.Xact, key.Args...)
	return err
}

// DeployFanOutChannel is the Postgres notification channel a deploy that owes its deploy.recorded
// events announces itself on, at the commit of the write that recorded it. Each process's fan-out
// worker listens on it (RunDeployFanOut).
const DeployFanOutChannel = "dispatch_deploy_fan_out"

func notifyDeployFanOut(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, '')`, DeployFanOutChannel)
	return err
}

// DeployWrittenEventType is the event Dispatch appends with each write of a deploy row, in the
// write's transaction: a deploy RecordDeploy records, and a production run RecordProductionDeploys
// records or a rerun of it moves to a new build. Its payload is the row as the write left it
// (displaymodel.Deploy, the row GET /api/v1/deploys answers), so a reader of the log holds every
// deploy, where deploy.recorded tells only the open issues that check the program live. A deploy is
// a fact of the whole deployment, and an event needs an owner that names where it is published, so
// the event is appended on each project that names the deploy's repository as one of its own
// (events.RepositoryProjects), one event a project; a repository no project names gets none. It is
// quiet (events.Quiet): it records a fact for the log's readers and wakes nobody.
const DeployWrittenEventType = "deploy.written"

// errDeployProjectsMoved is a deploy write's read, under its hold, of the projects that name its
// repository finding them other than the ones it holds (heldDeployProjects): the write rolls back
// and is held again, at most deployHoldAttempts times in all.
var errDeployProjectsMoved = fmt.Errorf("%w: the projects that name the deploy's repository moved", store.ErrHoldStale)

// deployHoldAttempts is how many times a deploy write reads and takes its hold before it answers
// errDeployProjectsMoved: the projects that name a repository move only where a project's default
// repository or an issue's repository is written between the read and the hold.
const deployHoldAttempts = 3

// deployHold is the hold of a deploy write of repo's program, taken before its transaction
// begins: the program's lock (deployProgramKey), then the owners of the projects that name repo
// (events.RepositoryProjects), which Broker.AppendOnProjects takes in the same order inside it
// (appendDeployWritten). It answers the projects it holds, which the write reads again under the
// hold (heldDeployProjects).
func deployHold(ctx context.Context, pool *store.Pool, repo, program string) ([]store.HoldStep, []string, error) {
	projects, err := events.RepositoryProjects(ctx, pool, repo)
	if err != nil {
		return nil, nil, err
	}
	steps := []store.HoldStep{store.HoldKeys(deployProgramKey(repo, program))}
	if len(projects) > 0 {
		owners := make([]store.Owner, len(projects))
		for index, project := range projects {
			owners[index] = store.ProjectOwner(project)
		}
		steps = append(steps, store.HoldOwners(owners...))
	}
	return steps, projects, nil
}

// heldDeployProjects is the projects that name repo, read in tx, or errDeployProjectsMoved where
// they are not held, the ones deployHold held.
func heldDeployProjects(ctx context.Context, tx pgx.Tx, repo string, held []string) ([]string, error) {
	projects, err := events.RepositoryProjects(ctx, tx, repo)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(projects, held) {
		return nil, fmt.Errorf("%w: they are %v, and the hold holds %v", errDeployProjectsMoved, projects, held)
	}
	return projects, nil
}

// appendDeployWritten appends one deploy.written of each of deploys, the rows as their writes left
// them, on each of projects, in tx (Broker.AppendOnProjects), and answers the events, which the
// caller publishes once tx commits. The writer the event names is the deploy's own (recorded_by).
func appendDeployWritten(ctx context.Context, tx pgx.Tx, broker *events.Broker, projects []string, deploys ...displaymodel.Deploy) ([]model.Event, error) {
	written := make([]model.Event, 0, len(projects)*len(deploys))
	for _, deploy := range deploys {
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: DeployWrittenEventType, Actor: deploy.RecordedBy, Payload: deploy})
		if err != nil {
			return nil, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	return written, nil
}

// RecordDeploy records deploy as its program's deployed build and answers the deploy and whether it
// is new. It waits before its transaction begins for the lock of the deploy's repository and
// program and the owner locks of the projects that name its repository (deployHold), and, for a new
// deploy, appends deploy.written on each of those projects in the transaction
// (appendDeployWritten), takes no issue-owner lock, and commits, then publishes those events
// through broker; the fan-out worker announces the deploy on each open issue with a live result
// later (FanOutDeploys).
//
// A deploy that names a generation is keyed by (repository, program, generation): the same
// generation again answers the stored row and records nothing; a generation below the program's
// newest, or a deployed_at before the current deploy's, is DeployNotNewest, so a new generation it
// records is the program's current deploy; and any other generation records a new deploy whatever
// its commit, so a roll of the same build with a new config opens a new observation window. A
// deploy with no generation keeps the rule of the senders deployed before generations: the current
// deploy's commit again records nothing, and a deployed_at before the current deploy's is
// DeployNotNewest. A deploy that records nothing appends no event.
func RecordDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	for attempt := 1; ; attempt++ {
		recorded, created, err := recordDeployOnce(ctx, pool, broker, deploy)
		if !errors.Is(err, errDeployProjectsMoved) || attempt == deployHoldAttempts {
			return recorded, created, err
		}
	}
}

// recordDeployOnce is one transaction of RecordDeploy, under its hold (deployHold).
func recordDeployOnce(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	steps, held, err := deployHold(ctx, pool, deploy.Repo, deploy.Program)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, steps...)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	stored, repeated, err := RepeatedDeploy(ctx, tx, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if repeated {
		return stored, false, nil
	}
	if deploy.Generation != nil {
		recorded, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3`, deploy.Repo, deploy.Program, *deploy.Generation))
		switch {
		case err == nil:
			return recorded, false, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return displaymodel.Deploy{}, false, err
		}
		var newest *int64
		if err := tx.QueryRow(ctx, `select max(generation) from deploys where repo = $1 and program = $2`,
			deploy.Repo, deploy.Program).Scan(&newest); err != nil {
			return displaymodel.Deploy{}, false, err
		}
		if newest != nil && *deploy.Generation < *newest {
			return displaymodel.Deploy{}, false, &DeployNotNewest{NewestGeneration: newest}
		}
	}
	current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if current.ID != 0 && deploy.DeployedAt.Before(current.DeployedAt) {
		return displaymodel.Deploy{}, false, &DeployNotNewest{Current: current}
	}
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	deploy, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	projects, err := heldDeployProjects(ctx, tx, deploy.Repo, held)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := notifyDeployFanOut(ctx, tx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return deploy, true, nil
}

// RepeatedDeploy is the stored deploy a record of deploy would answer unchanged (created=false)
// at deploy's own commit, and whether there is one: with a generation, that generation's row of
// the program where its commit is deploy's; with none, the program's current deploy where its
// commit is deploy's. It takes no lock: RecordDeploy reads it again under the program's lock.
func RepeatedDeploy(ctx context.Context, q store.Queryer, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	if deploy.Generation != nil {
		stored, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3 and commit_sha = $4`,
			deploy.Repo, deploy.Program, *deploy.Generation, deploy.Commit))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return displaymodel.Deploy{}, false, nil
		case err != nil:
			return displaymodel.Deploy{}, false, err
		}
		return stored, true, nil
	}
	current, err := currentDeploy(ctx, q, deploy.Repo, deploy.Program)
	if err != nil || current.ID == 0 || current.Commit != deploy.Commit {
		return displaymodel.Deploy{}, false, err
	}
	return current, true, nil
}

// productionDeployCandidatesQuery selects completed production jobs by the same class-derived
// literal set as shippingJobs and Production.Conclusion.
var productionDeployCandidatesQuery = `select r.run_id, r.head_sha, r.run_attempt, r.url, job.completed_at
		from delivery_runs r
		join lateral (select j.completed_at from delivery_run_jobs j
			where j.repo = r.repo and j.run_id = r.run_id and j.name = any($2)
				and j.conclusion in (` + passingJobConclusionsSQL + `) and j.completed_at is not null
				and ($3::text is null or j.apply_step is distinct from $3 or j.apply_step_conclusion in (` + passingJobConclusionsSQL + `))
			order by j.completed_at, j.name limit 1) job on true
		left join deploys d on d.source = 'delivery_run' and d.run_id = r.run_id
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
			and (d.id is null or (d.commit_sha, d.run_completed_at, d.run_attempt, d.url)
				is distinct from (r.head_sha, job.completed_at, r.run_attempt, r.url))
		order by job.completed_at, r.run_id`

// RecordProductionDeploys observes each successful production job in completion order. The
// source completion is stored separately from deployed_at: a rerun of the current build must
// be remembered without starting a new interval for its existing results. A deploy of a new build
// owes its deploy.recorded events (fanned_out_at null), which the fan-out worker appends after the
// commit; the first deploys a repository records, and a rerun of the current build, owe none. Each
// row it writes, a new run's or a rerun's that moves its row, gets its deploy.written on each project
// that names the deploy repository, in the same transaction (appendDeployWritten), published
// through broker once it commits. It waits before its transaction begins for the program lock of
// the deploy repository's delivery program and the owners of those projects (deployHold), and
// claims the delivery ctx carries in the transaction after it. Where another transaction holds that
// claim, the attempt rolls back, the program lock with it, so the probe that then waits for the
// claim holds no program lock (waitForClaim): an older writer that holds the claim and waits for
// the program lock forms no cycle with it. The attempt then runs again, the program lock first and
// the claim after it (retryClaim).
func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	return retryClaim(ctx, pool, func() (int, error) {
		for attempt := 1; ; attempt++ {
			recorded, err := recordProductionDeploysOnce(ctx, pool, broker, settings)
			if !errors.Is(err, errDeployProjectsMoved) || attempt == deployHoldAttempts {
				return recorded, err
			}
		}
	})
}

// recordProductionDeploysOnce is one transaction of RecordProductionDeploys. It answers
// *claimBusy, having rolled back, where another transaction holds the delivery's claim.
func recordProductionDeploysOnce(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	steps, held, err := deployHold(ctx, pool, settings.DeployRepo, "delivery")
	if err != nil {
		return 0, err
	}
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, steps...)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, settings.DeployRepo, "delivery"); err != nil {
		return 0, err
	}
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return 0, err
	}
	var boot bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, settings.DeployRepo).Scan(&boot); err != nil {
		return 0, err
	}
	production := settings.Production()
	// Production.Job selects the earliest successful production job, breaking ties by name;
	// Production.Conclusion excludes a configured apply step that did not succeed (model.go).
	rows, err := tx.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return 0, err
	}
	var candidates []displaymodel.Deploy
	for rows.Next() {
		deploy := displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}
		if err := rows.Scan(&deploy.RunID, &deploy.Commit, &deploy.RunAttempt, &deploy.URL, &deploy.DeployedAt); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, deploy)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		return 0, err
	}
	owed := false
	stored := make([]displaymodel.Deploy, 0, len(candidates))
	for _, deploy := range candidates {
		current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return 0, err
		}
		completed := deploy.DeployedAt
		same := current.ID != 0 && current.Commit == deploy.Commit
		if same {
			deploy.DeployedAt = current.DeployedAt
		}
		// A row that owes no events is written fanned out; a rerun that moves a row to a new
		// build owes them again from the first issue, and one that does not keeps the row's
		// fan-out as it stands.
		owes := !boot && !same
		owed = owed || owes
		row, err := scanDeploy(tx.QueryRow(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end
			returning `+deployColumns,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed, owes))
		if err != nil {
			return 0, err
		}
		stored = append(stored, row)
	}
	projects, err := heldDeployProjects(ctx, tx, settings.DeployRepo, held)
	if err != nil {
		return 0, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, stored...)
	if err != nil {
		return 0, err
	}
	if owed {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return len(candidates), nil
}
