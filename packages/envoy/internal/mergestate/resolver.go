package mergestate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// ErrNoInstalledRepository is a topic's resolution that no installation of the App names, and a pull
// request's lookup or token that none covers: only an installation of the App on the repository
// changes it, so the reader waits UnresolvedWait before it tries again.
var ErrNoInstalledRepository = errors.New("no installed repository")

type Installation struct {
	ID           int64
	AccountLogin string
}

type RepositoryCatalog interface {
	ReadInstallations(context.Context) ([]Installation, error)
	ReadInstallationRepositoriesByID(context.Context, int64) ([]string, error)
}

type catalogRepositories struct {
	names []string
	err   error
}

type catalogSnapshot struct {
	source          RepositoryCatalog
	installations   []Installation
	installationErr error
	loaded          bool
	repositories    map[int64]catalogRepositories
}

func (s *catalogSnapshot) ReadInstallations(ctx context.Context) ([]Installation, error) {
	if !s.loaded {
		s.installations, s.installationErr = s.source.ReadInstallations(ctx)
		s.loaded = true
	}
	return s.installations, s.installationErr
}

func (s *catalogSnapshot) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	if result, ok := s.repositories[id]; ok {
		return result.names, result.err
	}
	if s.repositories == nil {
		s.repositories = make(map[int64]catalogRepositories)
	}
	names, err := s.source.ReadInstallationRepositoriesByID(ctx, id)
	s.repositories[id] = catalogRepositories{names: names, err: err}
	return names, err
}

func NewRepositoryResolver(catalog RepositoryCatalog) RepositoryResolver {
	snapshot := &catalogSnapshot{source: catalog}
	return func(ctx context.Context, p PullRequest) ([]PullRequest, error) {
		return resolveRepository(ctx, snapshot, p)
	}
}

func resolveRepository(ctx context.Context, catalog RepositoryCatalog, p PullRequest) ([]PullRequest, error) {
	installations, err := catalog.ReadInstallations(ctx)
	if err != nil {
		return nil, err
	}
	ownerTopic := contracts.SanitizeSubjectSegment(p.Owner)
	repoTopic := contracts.SanitizeSubjectSegment(p.Repo)
	var matches []PullRequest
	for _, installation := range installations {
		if !strings.EqualFold(contracts.SanitizeSubjectSegment(installation.AccountLogin), ownerTopic) {
			continue
		}
		repositories, err := catalog.ReadInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			return nil, err
		}
		for _, name := range repositories {
			owner, repo, ok := strings.Cut(name, "/")
			if ok && strings.EqualFold(contracts.SanitizeSubjectSegment(owner), ownerTopic) && strings.EqualFold(contracts.SanitizeSubjectSegment(repo), repoTopic) {
				canonical := PullRequest{Owner: owner, Repo: repo, Number: p.Number}
				if !slices.Contains(matches, canonical) {
					matches = append(matches, canonical)
				}
			}
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("%w: merge-state topic %s/%s resolves to no installed repository", ErrNoInstalledRepository, p.Owner, p.Repo)
	}
	return matches, nil
}
