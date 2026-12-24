package specresults

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DefaultRepositoryIDsFillCaller = "default_repository_ids_fill"

const (
	defaultRepositoryReadAttempts = 3
	defaultRepositoryReadBackoff  = 200 * time.Millisecond
	defaultRepositoryReadBound    = 15 * time.Second
)

// DefaultRepositoryIDsFill runs the boot pass and coalesces authority changes that
// arrive during a pass. A restart's boot pass recovers any unconfirmed projects.
type DefaultRepositoryIDsFill struct {
	db     *store.Pool
	client *githubapp.Client
	log    *slog.Logger
	wake   chan struct{}
	mu     sync.Mutex
	all    bool
	ids    map[int64]struct{}
	names  map[string]struct{}
}

func NewDefaultRepositoryIDsFill(db *store.Pool, client *githubapp.Client, log *slog.Logger) *DefaultRepositoryIDsFill {
	return &DefaultRepositoryIDsFill{db: db, client: client, log: log, wake: make(chan struct{}, 1)}
}

// Schedule takes no database or GitHub reads and never waits for the worker.
func (f *DefaultRepositoryIDsFill) Schedule(change store.GitHubAuthorityChange) {
	if f.client == nil || (!change.EveryRepository && len(change.RepositoryIDs) == 0 && len(change.Repositories) == 0) {
		return
	}
	f.mu.Lock()
	if change.EveryRepository {
		f.all, f.ids, f.names = true, nil, nil
	} else if !f.all {
		if len(change.RepositoryIDs) != 0 && f.ids == nil {
			f.ids = make(map[int64]struct{}, len(change.RepositoryIDs))
		}
		for _, id := range change.RepositoryIDs {
			f.ids[id] = struct{}{}
		}
		if len(change.Repositories) != 0 && f.names == nil {
			f.names = make(map[string]struct{}, len(change.Repositories))
		}
		for _, name := range change.Repositories {
			f.names[name] = struct{}{}
		}
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Run makes one boot pass, then reads again only on an authority wake.
func (f *DefaultRepositoryIDsFill) Run(ctx context.Context) {
	RefreshDefaultRepositoryIDs(ctx, f.db, f.client, f.log, store.GitHubAuthorityChange{EveryRepository: true})
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.wake:
			f.mu.Lock()
			all, ids, names := f.all, f.ids, f.names
			f.all, f.ids, f.names = false, nil, nil
			f.mu.Unlock()
			change := store.GitHubAuthorityChange{EveryRepository: all}
			for id := range ids {
				change.RepositoryIDs = append(change.RepositoryIDs, id)
			}
			for name := range names {
				change.Repositories = append(change.Repositories, name)
			}
			RefreshDefaultRepositoryIDs(ctx, f.db, f.client, f.log, change)
		}
	}
}

func FetchRepositoryIDs(ctx context.Context, client *githubapp.Client, repository string) (RepositoryIDs, error) {
	owner, name, _ := strings.Cut(repository, "/")
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return RepositoryIDs{}, err
	}
	return ReadRepositoryIDs(ctx, client, token, repository)
}

// RefreshDefaultRepositoryIDs makes one pass. Misses caused by an installation or repository
// refusal stay unconfirmed until an authority event or an authorized repository set.
func RefreshDefaultRepositoryIDs(ctx context.Context, db *store.Pool, client *githubapp.Client, log *slog.Logger, change store.GitHubAuthorityChange) {
	if client == nil || (!change.EveryRepository && len(change.RepositoryIDs) == 0 && len(change.Repositories) == 0) {
		return
	}
	ctx = githubrate.WithCaller(ctx, DefaultRepositoryIDsFillCaller)
	pending, err := ProjectsOwingRepositoryIDs(ctx, db, change)
	if err != nil {
		log.Warn("dispatch: could not list unconfirmed default repositories", "error", err)
		return
	}
	var ids RepositoryIDs
	var readErr error
	for i, project := range pending {
		if err := ctx.Err(); err != nil {
			log.Warn("dispatch: the default repository ID fill ended before reading every pending project", "unprocessed", len(pending)-i, "error", err)
			return
		}
		if i == 0 || project.Repo != pending[i-1].Repo {
			ids, readErr = retryRepositoryIDs(ctx, client, project.Repo)
			if readErr != nil {
				log.Warn("dispatch: gave up confirming default repository IDs", "repository", project.Repo, "error", readErr)
			}
		}
		if readErr != nil {
			continue
		}
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			return FillDefaultRepositoryIDs(ctx, tx, project, ids)
		}); err != nil {
			log.Warn("dispatch: default repository ID fill could not store its decision", "project", project.Project, "repository", project.Repo, "error", err)
		}
	}
}

func retryRepositoryIDs(ctx context.Context, client *githubapp.Client, repository string) (RepositoryIDs, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultRepositoryReadBound)
	defer cancel()
	for attempt := 1; ; attempt++ {
		ids, err := FetchRepositoryIDs(ctx, client, repository)
		if err == nil || attempt == defaultRepositoryReadAttempts || !transientRepositoryRead(err) {
			return ids, err
		}
		if err := clock.Real().Sleep(ctx, defaultRepositoryReadBackoff<<uint(attempt-1)); err != nil {
			return RepositoryIDs{}, err
		}
	}
}

func transientRepositoryRead(err error) bool {
	if _, limited := githubapp.AsRateLimit(err); limited {
		return true
	}
	var status *githubapp.StatusError
	if errors.As(err, &status) {
		return status.Status == http.StatusTooManyRequests || status.Status >= 500
	}
	var transport net.Error
	return errors.As(err, &transport) || errors.Is(err, io.ErrUnexpectedEOF)
}
