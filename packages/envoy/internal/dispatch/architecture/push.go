package architecture

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	pushAfterCloseMessage        = "dispatch architecture: a push reached the importer after it began to close; this process imports nothing for it, and a source on that repository and branch, if any, is imported again at its next five-minute pass"
	pushRefusedMessage           = "dispatch architecture: a push reached the importer after it began to close; this process does not import the source for it, and the source is imported again at its next five-minute pass"
	importedAfterPushMessage     = "dispatch architecture: imported after a push"
	importAfterPushFailedMessage = "dispatch architecture: import after a push failed"
	pushesUncoveredMessage       = "dispatch architecture: the process stopped before an import covered these pushes; the next process's five-minute import repairs them"
	markDueFailedMessage         = "dispatch architecture: the sources of a push no import covered could not be marked for the next five-minute import; each is imported again once an hour has passed since its last successful sync, and one whose last sync refused its notes at its next push or a person's sync"
)

const markDueTimeout = 5 * time.Second

type pushedSource struct {
	branch string
	at     []time.Time
}

func (i *Importer) Pushed(ctx context.Context, repo, branch string) error {
	if !i.HasApp() {
		return nil
	}
	if i.owner.Err() != nil {
		slog.Warn(pushAfterCloseMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch))
		i.readAtNextPass(repo, branch)
		return nil
	}
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo from architecture_sources
		where enabled and lower(repo) = lower($1) and branch = $2
		order by project_key, id
	`, repo, branch)
	var sources []EnabledSource
	if err == nil {
		sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EnabledSource])
	}
	if err != nil {
		return fmt.Errorf("read the architecture sources on %s at branch %s: %w",
			githubapp.ShownBody(repo), githubapp.ShownBody(branch), err)
	}
	refused := false
	for _, source := range sources {
		if !i.recordPush(source, branch) {
			refused = true
		}
	}
	if refused {
		i.readAtNextPass(repo, branch)
	}
	return nil
}

func (i *Importer) readAtNextPass(repo, branch string) {
	ctx, cancel := context.WithTimeout(context.Background(), markDueTimeout)
	defer cancel()
	if _, err := i.store.Pool.Exec(ctx, `
		update architecture_sources set succeeded_at = null, failed_tree_due = true
		where enabled and lower(repo) = lower($1) and branch = $2
	`, repo, branch); err != nil {
		slog.Warn(markDueFailedMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch), "error", err)
	}
}

func (i *Importer) recordPush(source EnabledSource, branch string) bool {
	key := syncKey(source.Project, source.Repo)
	i.pushMu.Lock()
	defer i.pushMu.Unlock()
	pending, running := i.pushes[key]
	if !running {
		if !i.running.Begin(1) {
			pushLogger(source, branch).Warn(pushRefusedMessage)
			return false
		}
		pending = &pushedSource{}
		i.pushes[key] = pending
		go i.importPushes(source)
	}
	pending.branch = branch
	pending.at = append(pending.at, time.Now())
	return true
}

func (i *Importer) importPushes(source EnabledSource) {
	defer i.running.Done()
	key := syncKey(source.Project, source.Repo)
	owner := githubrate.WithCaller(i.owner, string(githubreads.ArchitectureImport))
	for {
		i.pushMu.Lock()
		pending := i.pushes[key]
		newest, branch := pending.at[len(pending.at)-1], pending.branch
		i.pushMu.Unlock()
		synced, servedAt, err := i.syncAfter(owner, source.Project, source.Repo, newest)
		if i.afterPushSync != nil {
			i.afterPushSync()
		}
		var refused *contentFailure
		read := err == nil || errors.Is(err, ErrNoSource) || errors.As(err, &refused)
		covered, uncovered, stopping, again := i.coverPushes(key, servedAt, read)
		switch {
		case err == nil:
			commit := ""
			if synced.LastCommit != nil {
				commit = *synced.LastCommit
			}
			pushLogger(source, branch).Info(importedAfterPushMessage, "commit", commit, "pushes", covered)
		case errors.Is(err, ErrNoSource), stopping:
		default:
			pushLogger(source, branch).Warn(importAfterPushFailedMessage, "pushes", covered, "error", err)
			if refused == nil {
				i.readAtNextPass(source.Repo, branch)
			}
		}
		if uncovered > 0 {
			pushLogger(source, branch).Warn(pushesUncoveredMessage, "pushes", uncovered)
			i.readAtNextPass(source.Repo, branch)
		}
		if !again {
			return
		}
	}
}

func pushLogger(source EnabledSource, branch string) *slog.Logger {
	return slog.With("project", source.Project,
		"repo", githubapp.ShownBody(source.Repo), "branch", githubapp.ShownBody(branch))
}

func (i *Importer) coverPushes(key string, servedAt time.Time, whole bool) (covered, uncovered int, stopping, again bool) {
	i.pushMu.Lock()
	defer i.pushMu.Unlock()
	pending := i.pushes[key]
	stopping = i.owner.Err() != nil
	if whole || !stopping {
		for covered < len(pending.at) && !pending.at[covered].After(servedAt) {
			covered++
		}
		pending.at = pending.at[covered:]
	}
	if !stopping && len(pending.at) > 0 {
		return covered, 0, false, true
	}
	delete(i.pushes, key)
	return covered, len(pending.at), stopping, false
}
