package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	cursor, err := store.ReadRepositoryIdentityCursor(ctx, r.pool)
	if err != nil {
		return err
	}
	names, err := refs.RepositoryNames(ctx, r.pool, cursor.After, repositoryIdentityBatch)
	if err != nil {
		return fmt.Errorf("list repository identity names: %w", err)
	}
	if len(names) == 0 && cursor.After == "" {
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
	through, visited := cursor.After, 0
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
	exhausted := visited == len(names) && len(names) < repositoryIdentityBatch
	if _, err := store.CommitRepositoryIdentityBatch(ctx, r.pool, cursor, through, exhausted, observations); err != nil {
		return errors.Join(append(failures, err)...)
	}
	return errors.Join(failures...)
}
