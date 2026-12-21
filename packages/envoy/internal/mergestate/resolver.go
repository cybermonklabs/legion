package mergestate

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// Installation is one installation of the GitHub App: its ID and the login of the account it is
// installed on.
type Installation struct {
	ID           int64
	AccountLogin string
}

// RepositoryCatalog supplies authoritative names to one discovery pass, read fresh rather than
// from a cache. A subject is lossy: a dot and an underscore can name the same topic, never the
// same lookup.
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

// NewRepositoryResolver resolves a topic's pull request to every installed repository whose name
// the topic's subject spells. It reads catalog once per resolver, so one Reader pass shares one
// snapshot and the next pass reads the catalog again.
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
		return nil, fmt.Errorf("merge-state topic %s resolves to no installed repository", shownRepository(p))
	}
	return matches, nil
}

// shownRepository is p's owner and repository as a diagnostic shows them. A topic record's tokens
// come from a session's stored interest topic, which can hold a lone carriage return, and a
// diagnostic shows such an identifier only as lonecr.LoneCRWords.
func shownRepository(p PullRequest) string {
	return lonecr.Diagnostic(p.Owner) + "/" + lonecr.Diagnostic(p.Repo)
}
