package api

import (
	"context"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) prepareOpeningImport(ctx context.Context, project, parent string, repository *string, externalRepo, externalNumber string, explicitPull bool) (*model.OpeningGitHubReference, error) {
	if externalRepo == "" {
		return nil, nil
	}
	number, err := strconv.ParseUint(externalNumber, 10, 31)
	if err != nil || number == 0 {
		return nil, nil
	}
	opening := &model.OpeningGitHubReference{Repository: externalRepo, Number: int(number)}
	if s.deps.GitHub == nil {
		if explicitPull {
			return nil, nil
		}
		return opening, nil
	}
	pool := s.deps.Store.Pool
	if repository == nil && parent != "" {
		var parentProject string
		if err := pool.QueryRow(ctx, `select coalesce((select project_key from issues where key = $1), '')`, parent).Scan(&parentProject); err != nil {
			return nil, err
		}
		if parentProject == project {
			repository, err = refs.IssueRepository(ctx, pool, parent)
			if err != nil {
				return nil, err
			}
		}
	}
	if repository == nil {
		if err := pool.QueryRow(ctx, `select default_repo from projects where key = $1`, project).Scan(&repository); err != nil {
			return nil, err
		}
	}
	s.readOpeningImport(ctx, repository, opening, explicitPull)
	if explicitPull && (opening.RepositoryID == 0 || opening.PullID == 0) {
		return nil, nil
	}
	return opening, nil
}

func (s *server) retryOpeningImport(ctx context.Context, issue, externalRepo, externalNumber string, explicitPull bool) (*model.OpeningGitHubReference, error) {
	if s.deps.GitHub == nil {
		return nil, nil
	}
	pool := s.deps.Store.Pool
	repository, err := refs.IssueRepository(ctx, pool, issue)
	if err != nil {
		return nil, err
	}
	opening, err := workflowstore.ReadOpeningGitHubReference(ctx, pool, issue, repository)
	if err != nil {
		return nil, err
	}
	if opening == nil || opening.Kind == "issue" || opening.RepositoryID != 0 || opening.PullID != 0 ||
		!strings.EqualFold(opening.Repository, externalRepo) || strconv.Itoa(opening.Number) != externalNumber {
		return nil, nil
	}
	s.readOpeningImport(ctx, repository, opening, explicitPull || opening.Kind == "pull_request")
	if opening.Kind == "" || opening.Kind == "pull_request" && (opening.RepositoryID == 0 || opening.PullID == 0) {
		return nil, nil
	}
	return opening, nil
}

func (s *server) readOpeningImport(ctx context.Context, repository *string, opening *model.OpeningGitHubReference, explicitPull bool) {
	if repository == nil || !strings.EqualFold(opening.Repository, *repository) {
		return
	}
	kind := "pull_request"
	if !explicitPull {
		var err error
		kind, err = s.deps.Attributor.ReadOpeningGitHubKind(ctx, s.deps.GitHub, opening.Repository, opening.Number)
		if err != nil {
			return
		}
	}
	if kind == "pull_request" {
		pull, err := s.deps.Attributor.ReadOriginalTaskPull(ctx, s.deps.Store.Pool, s.deps.GitHub, opening.Repository, opening.Number, s.clock().Now())
		if err != nil || !strings.EqualFold(opening.Repository, pull.VerifiedHeadRepository) {
			return
		}
		if pull.PullRepositoryID > 0 && pull.PullRequestID > 0 {
			opening.RepositoryID, opening.PullID = pull.PullRepositoryID, pull.PullRequestID
		}
	}
	opening.Kind = kind
}
