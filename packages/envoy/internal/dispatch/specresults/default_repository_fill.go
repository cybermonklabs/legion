package specresults

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	defaultRepositoryReadAttempts = 3
	defaultRepositoryReadBackoff  = 200 * time.Millisecond
	defaultRepositoryReadBound    = 15 * time.Second
)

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
	ctx = githubrate.WithCaller(ctx, "default_repository_ids_fill")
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
