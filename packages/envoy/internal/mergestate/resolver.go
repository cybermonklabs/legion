package mergestate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ErrNoInstalledRepository is an answer only a change of the App's installations changes: no
// installation names the repository, the installation that covers it is suspended, or GitHub has
// no installation for it. A record that gets it waits for an installation event, and at most a day
// (Record.AwaitsEvent). The listener ends the wait at an installation's creation or unsuspension,
// at repositories added to an installation, at a repository's creation, rename or transfer, at any
// webhook that owes the record a read, at a new session, and at its own first scan and store
// readiness. GitHub sends those events to the App's webhook, Dispatch asks GitHub to redeliver a
// delivery the listener failed until one is answered or 72 hours pass, and a listener whose store
// was not ready when it answered one ends every wait it scans once its store is; the day covers a
// wake lost with no redelivery.
var ErrNoInstalledRepository = errors.New("no installed repository")

// Installation is one installation of the App as GitHub lists it. A suspended installation's
// repositories are not listed: GitHub mints no token for it.
type Installation struct {
	ID           int64
	AccountLogin string
	Suspended    bool
}

type RepositoryCatalog interface {
	ReadInstallations(context.Context) ([]Installation, error)
	ReadInstallationRepositoriesByID(context.Context, int64) ([]string, error)
}

type freshToken struct{ minted bool }

type freshTokenKey struct{}

func withFreshToken(ctx context.Context, fresh bool) (context.Context, *freshToken) {
	if !fresh {
		return ctx, nil
	}
	state := &freshToken{}
	return context.WithValue(ctx, freshTokenKey{}, state), state
}

// FreshToken reports whether a RepositoryCatalog's ReadInstallationRepositoriesByID or a GitHub's
// MergeStates should read with a token minted for the read: the reader asks for it on the first
// resolution or read after an installation event, since a token minted before repositories were
// added to an installation may not see them.
func FreshToken(ctx context.Context) bool {
	_, fresh := ctx.Value(freshTokenKey{}).(*freshToken)
	return fresh
}

// FreshTokenMinted records that the call no longer reads with the token cached before it: it
// minted and cached a replacement, or dropped the cached token so that the next call mints. The
// reader spends the record's one fresh read only then, so a call that fails before that, such as
// an installations listing GitHub answers 502, leaves the fresh read for the next try instead of
// retrying with the old token.
func FreshTokenMinted(ctx context.Context) {
	if state, fresh := ctx.Value(freshTokenKey{}).(*freshToken); fresh {
		state.minted = true
	}
}

type catalogRepositories struct {
	names  []string
	err    error
	minted bool
}

type catalogListing struct {
	id    int64
	fresh bool
}

type catalogSnapshot struct {
	source          RepositoryCatalog
	installations   []Installation
	installationErr error
	loaded          bool
	repositories    map[catalogListing]catalogRepositories
}

func (s *catalogSnapshot) ReadInstallations(ctx context.Context) ([]Installation, error) {
	if !s.loaded {
		s.installations, s.installationErr = s.source.ReadInstallations(ctx)
		s.loaded = true
	}
	return s.installations, s.installationErr
}

func (s *catalogSnapshot) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	listing := catalogListing{id: id, fresh: FreshToken(ctx)}
	for _, key := range []catalogListing{{id: id, fresh: true}, listing} {
		if result, ok := s.repositories[key]; ok {
			if result.minted {
				FreshTokenMinted(ctx)
			}
			return result.names, result.err
		}
	}
	if s.repositories == nil {
		s.repositories = make(map[catalogListing]catalogRepositories)
	}
	call, fresh := withFreshToken(ctx, listing.fresh)
	names, err := s.source.ReadInstallationRepositoriesByID(call, id)
	minted := fresh != nil && fresh.minted
	if minted {
		FreshTokenMinted(ctx)
	}
	s.repositories[listing] = catalogRepositories{names: names, err: err, minted: minted}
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
		if installation.Suspended || !strings.EqualFold(contracts.SanitizeSubjectSegment(installation.AccountLogin), ownerTopic) {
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
