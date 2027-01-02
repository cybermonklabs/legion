package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

func scanDeploy(row pgx.Row, extra ...any) (model.Deploy, error) {
	var deploy model.Deploy
	var actor []byte
	if err := row.Scan(append([]any{&deploy.ID, &deploy.Repo, &deploy.Program, &deploy.Commit, &deploy.DeployedAt,
		&deploy.Source, &deploy.RunID, &deploy.RunAttempt, &deploy.URL, &deploy.RecordedAt, &actor,
		&deploy.Generation, &deploy.ImageDigest, &deploy.ConfigFingerprint}, extra...)...); err != nil {
		return model.Deploy{}, err
	}
	if err := json.Unmarshal(actor, &deploy.RecordedBy); err != nil {
		return model.Deploy{}, err
	}
	return deploy, nil
}

func CurrentDeploys(ctx context.Context, q store.Queryer, repo string) ([]model.Deploy, error) {
	rows, err := q.Query(ctx, currentDeploysOfRepository, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deploys := []model.Deploy{}
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, deploy)
	}
	return deploys, rows.Err()
}

func currentDeploy(ctx context.Context, q store.Queryer, repo, program string) (model.Deploy, error) {
	deploy, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where id = (`+currentDeployOfPair+`)`, repo, program))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Deploy{}, nil
	}
	return deploy, err
}

type DeployNotNewest struct {
	Current          model.Deploy
	NewestGeneration *int64
}

func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	if _, err := advisorystore.LockDeployProgramSet(repo, advisorystore.Shared).Exec(ctx, tx); err != nil {
		return err
	}
	_, err := advisorystore.LockDeployProgram(repo, program, advisorystore.Exclusive).Exec(ctx, tx)
	return err
}

// LockCheckedDeploys excludes writers before the close compares current rows.
// Lock repositories and programs in sorted order, before any row or owner lock.
// An empty program list means selection depends on the whole repository's set.
func LockCheckedDeploys(ctx context.Context, tx pgx.Tx, repo string, programs []string) error {
	if len(programs) == 0 {
		lock := store.AdvisoryLock{Key: `hashtextextended('deploy-program-set:' || $1, 0)`, Arg: repo}
		return store.LockRegistered(ctx, tx, lock, advisorystore.LockDeployProgramSet(repo, advisorystore.Exclusive), advisorystore.Exclusive)
	}
	for _, program := range programs {
		lock := store.AdvisoryLock{Key: `hashtextextended('deploy:' || $1, 0)`, Arg: repo + ":" + program}
		if err := store.LockRegistered(ctx, tx, lock, advisorystore.LockDeployProgram(repo, program, advisorystore.Shared), advisorystore.Shared); err != nil {
			return err
		}
	}
	return nil
}

const DeployFanOutChannel = "dispatch_deploy_fan_out"

func notifyDeployFanOut(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, '')`, DeployFanOutChannel)
	return err
}

func appendDeployWritten(ctx context.Context, tx pgx.Tx, broker *events.Broker, projects []string, current bool, deploys ...model.Deploy) ([]model.Event, error) {
	written := make([]model.Event, 0, len(projects)*len(deploys))
	for _, deploy := range deploys {
		payload := model.NewDeployWrittenEventPayload(deploy, current)
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.DeployWritten.New(model.Event{}, deploy.RecordedBy, payload))
		if err != nil {
			return nil, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	return written, nil
}

func RecordDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy model.Deploy) (model.Deploy, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return model.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return model.Deploy{}, false, err
	}
	projects, err := broker.LockRepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if pointed, err := pointedDeploy(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return model.Deploy{}, false, err
	} else if pointed == 0 {
		if _, err := pointLatestDeploy(ctx, tx, deploy.Repo, deploy.Program); err != nil {
			return model.Deploy{}, false, err
		}
	}
	stored, repeated, err := RepeatedDeploy(ctx, tx, deploy)
	if err != nil {
		return model.Deploy{}, false, err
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
			return model.Deploy{}, false, err
		}
		var newest *int64
		if err := tx.QueryRow(ctx, `select max(generation) from deploys where repo = $1 and program = $2`,
			deploy.Repo, deploy.Program).Scan(&newest); err != nil {
			return model.Deploy{}, false, err
		}
		if newest != nil && *deploy.Generation < *newest {
			return model.Deploy{}, false, &DeployNotNewest{NewestGeneration: newest}
		}
	}
	current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if current.ID != 0 && deploy.DeployedAt.Before(current.DeployedAt) {
		return model.Deploy{}, false, &DeployNotNewest{Current: current}
	}
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	deploy, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
	if err != nil {
		return model.Deploy{}, false, err
	}
	promoted, err := keepRouteDeployPointer(ctx, tx, deploy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, promoted, deploy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if promoted {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return model.Deploy{}, false, err
		}
	} else {
		deploy.OrderOutcome = string(OrderUnresolved)
		if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = $1`, deploy.ID); err != nil {
			return model.Deploy{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Deploy{}, false, err
	}
	broker.Publish(written...)
	return deploy, true, nil
}

func RepeatedDeploy(ctx context.Context, q store.Queryer, deploy model.Deploy) (model.Deploy, bool, error) {
	if deploy.Generation != nil {
		stored, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3 and commit_sha = $4`,
			deploy.Repo, deploy.Program, *deploy.Generation, deploy.Commit))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return model.Deploy{}, false, nil
		case err != nil:
			return model.Deploy{}, false, err
		}
		return stored, true, nil
	}
	current, err := currentDeploy(ctx, q, deploy.Repo, deploy.Program)
	if err != nil || current.ID == 0 || current.Commit != deploy.Commit {
		return model.Deploy{}, false, err
	}
	return current, true, nil
}
