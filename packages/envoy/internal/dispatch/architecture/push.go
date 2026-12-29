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
)

type pushedSource struct {
	branch string
	at     []time.Time
}

// Pushed marks each enabled source on repo at branch for the importer's next pass in tx, its
// caller's transaction: succeeded_at null, which scheduledSources reads as due. It answers start,
// which begins the import of those sources, and starts nothing itself. The caller runs start only
// once tx has committed, so a mark that did not commit starts no import, and a mark that committed
// leaves the source due at the next pass of any process until an import covers it: a process that
// stops before start runs, and an import that fails without recording a refusal of the notes,
// leave it due. An import that records a refusal of the notes clears the mark, as one that
// succeeds does, and the pass then leaves the source until its next push or a person's sync.
// start returns without waiting for the import.
//
// An importer with no GitHub App (HasApp false) marks nothing and answers a nil start. A start
// run once the importer has begun to close (Close) starts nothing and logs so; the next process's
// pass imports the marked sources.
func (i *Importer) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (start func(), err error) {
	if !i.HasApp() {
		return nil, nil
	}
	sources, err := markDue(ctx, i.store.Pool, repo, branch)
	if err != nil {
		return nil, err
	}
	return func() {
		if i.owner.Err() != nil {
			slog.Warn(pushAfterCloseMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch))
			return
		}
		for _, source := range sources {
			i.recordPush(source, branch)
		}
	}, nil
}

// markDue marks each enabled source on repo at branch for the next pass in tx and answers them.
func markDue(ctx context.Context, tx interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, repo, branch string) ([]EnabledSource, error) {
	rows, err := tx.Query(ctx, `
		update architecture_sources set succeeded_at = null
		where enabled and lower(repo) = lower($1) and branch = $2
		returning project_key, repo
	`, repo, branch)
	var sources []EnabledSource
	if err == nil {
		sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EnabledSource])
	}
	if err != nil {
		return nil, fmt.Errorf("mark the architecture sources on %s at branch %s for the next import: %w",
			githubapp.ShownBody(repo), githubapp.ShownBody(branch), err)
	}
	return sources, nil
}

func (i *Importer) recordPush(source EnabledSource, branch string) {
	key := syncKey(source.Project, source.Repo)
	i.pushMu.Lock()
	defer i.pushMu.Unlock()
	pending, running := i.pushes[key]
	if !running {
		if !i.running.Begin(1) {
			pushLogger(source, branch).Warn(pushRefusedMessage)
			return
		}
		pending = &pushedSource{}
		i.pushes[key] = pending
		go i.importPushes(source)
	}
	pending.branch = branch
	pending.at = append(pending.at, time.Now())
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
		}
		if uncovered > 0 {
			pushLogger(source, branch).Warn(pushesUncoveredMessage, "pushes", uncovered)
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
