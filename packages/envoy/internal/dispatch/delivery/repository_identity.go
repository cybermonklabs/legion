package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	repositoryIdentityBatch        = 25
	repositoryIdentityRESTAttempts = 100
	repositoryIdentitiesStep       = "repository-identities"
)

var errRepositoryIdentityBudget = errors.New("the repository identity pass spent its REST allowance")

func (r *Reconcile) reconcileRepositoryIdentities(ctx context.Context) error {
	if r.github == nil {
		return nil
	}
	after, err := repositoryIdentitiesAfter(ctx, r.pool)
	if err != nil {
		return err
	}
	names, err := refs.RepositoryNames(ctx, r.pool, after, repositoryIdentityBatch)
	if err != nil {
		return fmt.Errorf("list repository identity names: %w", err)
	}
	if len(names) == 0 && after == "" {
		return nil
	}
	var permitMu sync.Mutex
	attempts := 0
	readCtx := githubapp.WithRESTRequestPermit(ctx, func(context.Context) error {
		permitMu.Lock()
		defer permitMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempts == repositoryIdentityRESTAttempts {
			return errRepositoryIdentityBudget
		}
		attempts++
		return nil
	})
	observations := make([]store.GitHubRepositoryObservation, 0, len(names))
	var failures []error
	through, visited := after, 0
	for _, full := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		owner, name, err := refs.SplitGitHubRepo(full)
		if err != nil {
			through, visited = full, visited+1
			continue
		}
		token, readErr := r.github.RepositoryToken(readCtx, owner, name)
		var repository githubapp.Repository
		if readErr == nil {
			repository, readErr = r.github.RepositoryAuthorityREST(readCtx, githubapp.InstallationCredential(token), owner, name)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if errors.Is(readErr, errRepositoryIdentityBudget) {
			break
		}
		if _, limited := githubapp.AsRateLimit(readErr); limited {
			failures = append(failures, readErr)
			break
		}
		through, visited = full, visited+1
		if readErr != nil {
			if !errors.Is(readErr, githubapp.ErrRepositoryUnreadable) &&
				!errors.Is(readErr, githubapp.ErrNoInstallation) && !errors.Is(readErr, githubapp.ErrInstallationSuspended) {
				failures = append(failures, fmt.Errorf("read repository identity of %s: %w", full, readErr))
			}
			continue
		}
		if repository.ID <= 0 {
			failures = append(failures, fmt.Errorf("repository identity of %s names no positive id", full))
			continue
		}
		observations = append(observations, store.GitHubRepositoryObservation{
			Source:       store.GitHubRepositoryObservationREST,
			SourceKey:    store.GitHubCacheKey(full, strconv.FormatInt(repository.ID, 10), repository.Visibility),
			RepositoryID: repository.ID, QueriedRepository: full,
			Visibility: repository.Visibility, ObservedAt: r.clock.Now(),
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if visited == 0 && len(names) != 0 {
		return errors.Join(failures...)
	}
	if visited == len(names) && len(names) < repositoryIdentityBatch {
		through = ""
	}
	return errors.Join(append(failures, r.storeRepositoryIdentities(ctx, through, observations))...)
}

func repositoryIdentitiesAfter(ctx context.Context, pool *store.Pool) (string, error) {
	var after string
	err := pool.QueryRow(ctx, `select scope from delivery_reconcile_progress where step = $1`, repositoryIdentitiesStep).Scan(&after)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the last repository name asked for: %w", err)
	}
	return after, nil
}

func (r *Reconcile) storeRepositoryIdentities(ctx context.Context, through string, observations []store.GitHubRepositoryObservation) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := RecordReconcileProgress(ctx, tx, repositoryIdentitiesStep, through, r.clock.Now()); err != nil {
		return fmt.Errorf("record the last repository name asked for: %w", err)
	}
	for _, observation := range observations {
		if _, err := store.RecordGitHubRepositoryObservation(ctx, tx, observation); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
