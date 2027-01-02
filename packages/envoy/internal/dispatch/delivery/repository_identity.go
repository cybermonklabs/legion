package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	repositoryIdentityBatch        = 25
	repositoryIdentityRESTAttempts = 100
)

var errRepositoryIdentityBudget = errors.New("the repository identity pass spent its REST allowance")

func (r *Reconcile) reconcileRepositoryIdentities(ctx context.Context) error {
	if r.github == nil {
		return nil
	}
	var after string
	err := r.pool.QueryRow(ctx, `select repository from repository_identity_cursor`).Scan(&after)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the last repository name asked for: %w", err)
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
	readCtx := githubapp.WithRESTRequestPermit(ctx, func(_ context.Context, _ githubapp.RequestAttempt, _ func() error) (func(bool), *githubrate.Ticket, error) {
		permitMu.Lock()
		defer permitMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if attempts == repositoryIdentityRESTAttempts {
			return nil, nil, errRepositoryIdentityBudget
		}
		attempts++
		return func(bool) {}, nil, nil
	})
	observations := make([]github.RepositoryObservation, 0, len(names))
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
		observations = append(observations, github.RepositoryObservation{
			Source:       github.RepositoryObservationREST,
			SourceKey:    github.CacheKey(full, strconv.FormatInt(repository.ID, 10), repository.Visibility),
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

func (r *Reconcile) storeRepositoryIdentities(ctx context.Context, through string, observations []github.RepositoryObservation) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		insert into repository_identity_cursor (repository) values ($1)
		on conflict (singleton) do update set repository = excluded.repository`, through); err != nil {
		return fmt.Errorf("record the last repository name asked for: %w", err)
	}
	for _, observation := range observations {
		if _, err := github.RecordRepositoryObservation(ctx, tx, observation); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
