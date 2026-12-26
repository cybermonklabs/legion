package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deployFromRecord(row deliverydata.Deploy) (displaymodel.Deploy, error) {
	deploy := displaymodel.Deploy{ID: row.ID, Repo: row.Repo, Program: row.Program, Commit: row.Commit,
		DeployedAt: row.DeployedAt, Source: row.Source, RunID: row.RunID, RunAttempt: row.RunAttempt, URL: row.URL,
		RecordedAt: row.RecordedAt, Generation: row.Generation, ImageDigest: row.ImageDigest, ConfigFingerprint: row.ConfigFingerprint}
	if err := json.Unmarshal(row.RecordedBy, &deploy.RecordedBy); err != nil {
		return displaymodel.Deploy{}, err
	}
	return deploy, nil
}

// CurrentDeploys returns the newest deployment of each program with its recorded actor decoded.
func CurrentDeploys(ctx context.Context, q store.Queryer, repo string) ([]displaymodel.Deploy, error) {
	rows, err := deliverystore.CurrentDeploys(ctx, q, repo)
	if err != nil {
		return nil, err
	}
	deploys := make([]displaymodel.Deploy, 0, len(rows))
	for _, row := range rows {
		deploy, err := deployFromRecord(row)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, deploy)
	}
	return deploys, nil
}

func currentDeploy(ctx context.Context, q store.Queryer, repo, program string) (displaymodel.Deploy, error) {
	row, err := deliverystore.CurrentDeploy(ctx, q, repo, program)
	if err != nil || row.ID == 0 {
		return displaymodel.Deploy{}, err
	}
	return deployFromRecord(row)
}

// DeployNotNewest reports the existing deployment or generation that a proposed deploy precedes.
type DeployNotNewest struct {
	Current          displaymodel.Deploy
	NewestGeneration *int64
}

// Error describes the deployment or generation that is already newest.
func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

// DeployFanOutChannel wakes the background announcer after a deployment is recorded.
const DeployFanOutChannel = "dispatch_deploy_fan_out"

// DeployWrittenEventType identifies a deployment row written on its repository's projects.
const DeployWrittenEventType = "deploy.written"

// RecordDeploy records a non-repeated deploy, appends project events, and wakes the separate issue fan-out.
func RecordDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := deliverystore.LockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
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
		recorded, found, err := deliverystore.DeployAtGeneration(ctx, tx, deploy.Repo, deploy.Program, *deploy.Generation)
		if err != nil {
			return displaymodel.Deploy{}, false, err
		}
		if found {
			decoded, err := deployFromRecord(recorded)
			return decoded, false, err
		}
		newest, err := deliverystore.NewestDeployGeneration(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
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
	row, err := deliverystore.InsertRouteDeploy(ctx, tx, deliverydata.Deploy{
		Repo: deploy.Repo, Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt, URL: deploy.URL,
		RecordedBy: actor, Generation: deploy.Generation, ImageDigest: deploy.ImageDigest, ConfigFingerprint: deploy.ConfigFingerprint,
	})
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	deploy, err = deployFromRecord(row)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	projects, err := events.RepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	written, err := broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: DeployWrittenEventType, Actor: deploy.RecordedBy, Payload: deploy})
	if err != nil {
		return displaymodel.Deploy{}, false, fmt.Errorf("deploy %d: %w", deploy.ID, err)
	}
	if err := deliverystore.NotifyDeployFanOut(ctx, tx, DeployFanOutChannel); err != nil {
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

// RepeatedDeploy returns the stored repeat with its recorded actor decoded.
func RepeatedDeploy(ctx context.Context, q store.Queryer, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	if deploy.Generation == nil {
		current, err := currentDeploy(ctx, q, deploy.Repo, deploy.Program)
		if err != nil || current.ID == 0 || current.Commit != deploy.Commit {
			return displaymodel.Deploy{}, false, err
		}
		return current, true, nil
	}
	row, repeated, err := deliverystore.RepeatedDeployAtGeneration(ctx, q, deploy.Repo, deploy.Program, *deploy.Generation, deploy.Commit)
	if err != nil || !repeated {
		return displaymodel.Deploy{}, false, err
	}
	stored, err := deployFromRecord(row)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	return stored, true, nil
}

// RecordProductionDeploys imports changed production runs and appends their project events in one transaction.
func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := deliverystore.LockDeployProgram(ctx, tx, settings.DeployRepo, "delivery"); err != nil {
		return 0, err
	}
	production := settings.Production()
	currentSettings, err := deliverystore.ProductionSettingsCurrent(ctx, tx, settings.DeployRepo, production)
	if err != nil {
		return 0, err
	}
	if !currentSettings {
		return 0, nil
	}
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return 0, err
	}
	boot, err := deliverystore.ProductionDeploysBoot(ctx, tx, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	candidates, err := deliverystore.ProductionDeployCandidates(ctx, tx, settings.DeployRepo, production)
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
	for _, candidate := range candidates {
		deploy := deliverydata.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: actor,
			RunID: candidate.RunID, Commit: candidate.Commit, RunAttempt: candidate.RunAttempt, URL: candidate.URL, DeployedAt: candidate.DeployedAt}
		current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return 0, err
		}
		completed := deploy.DeployedAt
		same := current.ID != 0 && current.Commit == deploy.Commit
		if same {
			deploy.DeployedAt = current.DeployedAt
		}
		owes := !boot && !same
		owed = owed || owes
		row, err := deliverystore.UpsertProductionDeploy(ctx, tx, deploy, completed, owes)
		if err != nil {
			return 0, err
		}
		decoded, err := deployFromRecord(row)
		if err != nil {
			return 0, err
		}
		stored = append(stored, decoded)
	}
	projects, err := events.RepositoryProjects(ctx, tx, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	written := make([]model.Event, 0, len(projects)*len(stored))
	for _, deploy := range stored {
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: DeployWrittenEventType, Actor: deploy.RecordedBy, Payload: deploy})
		if err != nil {
			return 0, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	if owed {
		if err := deliverystore.NotifyDeployFanOut(ctx, tx, DeployFanOutChannel); err != nil {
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
