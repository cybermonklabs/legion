package mergestate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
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
			canonical := PullRequest{Owner: owner, Repo: repo, Number: p.Number}
			if ok && SameTopic(canonical, p) && !slices.Contains(matches, canonical) {
				matches = append(matches, canonical)
			}
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("%w: merge-state topic %s/%s resolves to no installed repository", ErrNoInstalledRepository, p.Owner, p.Repo)
	}
	return matches, nil
}

// SameTopic reports whether a and b name one merge-state topic, as discovery matches a topic to a
// repository: the same number, and owner and repository that, each spelled as one subject segment
// (contracts.SanitizeSubjectSegment), are equal without regard to letter case (strings.EqualFold).
// So acme/Site.IO#1 and acme/site_io#1 name one topic, while their records keep distinct keys. The
// listener groups a topic's records and the interest cache finds a record's sessions by it.
func SameTopic(a, b PullRequest) bool { return topicOf(a) == topicOf(b) }

// topicName is a merge-state topic as SameTopic compares it.
type topicName struct{ owner, repo, number string }

func topicOf(p PullRequest) topicName {
	return topicName{FoldCase(contracts.SanitizeSubjectSegment(p.Owner)), FoldCase(contracts.SanitizeSubjectSegment(p.Repo)), p.Number}
}

// FoldCase spells s the same as each string that strings.EqualFold holds equal to it: each rune
// becomes the least rune of its Unicode simple case folding orbit, the orbit EqualFold compares
// runes by.
func FoldCase(s string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, s)
}
