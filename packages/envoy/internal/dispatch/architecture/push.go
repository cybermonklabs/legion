package architecture

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	pushAfterCloseMessage         = "dispatch architecture: a push reached the importer after it began to close; this process imports nothing for it, and the next process's start pass imports each source the push marked"
	eventRefusedMessage           = "dispatch architecture: an event reached the importer after it began to close; this process does not import the source for it"
	importedAfterEventMessage     = "dispatch architecture: imported after an event"
	importAfterEventFailedMessage = "dispatch architecture: import after an event failed"
	importRetryMessage            = "dispatch architecture: import after an event failed on GitHub; trying it again"
	eventsUncoveredMessage        = "dispatch architecture: the process stopped before an import covered these events; the next process's start pass imports a source whose push mark no import cleared"
)

const (
	eventPush  = "push"
	eventGrant = "grant"
	eventSave  = "save"
)

const markDueTimeout = 5 * time.Second

const (
	pushRetries   = 4
	pushRetryWait = 30 * time.Second
)

type pushedSource struct {
	branch string
	event  string
	at     []time.Time
}

// Pushed marks each enabled source on repo at branch, so a start pass reads it until an import
// covers the push, and imports each. It answers only once the marks are written.
func (i *Importer) Pushed(ctx context.Context, repo, branch string) error {
	if !i.HasApp() {
		return nil
	}
	sources, err := i.markDue(ctx, repo, branch)
	if err != nil {
		return err
	}
	if i.owner.Err() != nil {
		slog.Warn(pushAfterCloseMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch))
		return nil
	}
	for _, source := range sources {
		i.recordEvent(source, branch, eventPush)
	}
	return nil
}

// Granted imports each enabled source whose last read GitHub refused the App for its access (no
// installation, a suspended one, or a repository the installation does not grant), where the
// source's installation is installationID or its repository's owner is account. GitHub sends such
// a grant when an installation is created or unsuspended or repositories are added to it.
func (i *Importer) Granted(ctx context.Context, installationID int64, account string) error {
	if !i.HasApp() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markDueTimeout)
	defer cancel()
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo, branch from architecture_sources
		where enabled and failed_tree_kind = $1 and `+currentFailure+`
		  and (installation_id = $2 or ($3::text <> '' and lower(split_part(repo, '/', 1)) = lower($3::text)))
		order by project_key, id
	`, failedAuthority, installationID, account)
	var granted []struct{ Project, Repo, Branch string }
	if err == nil {
		granted, err = pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Project, Repo, Branch string }])
	}
	if err != nil {
		return fmt.Errorf("list the architecture sources installation %d or account %s grants: %w",
			installationID, githubapp.ShownBody(account), err)
	}
	for _, source := range granted {
		i.recordEvent(EnabledSource{Project: source.Project, Repo: source.Repo}, source.Branch, eventGrant)
	}
	return nil
}

// Saved imports a source a person saved in Settings. The save leaves the source with no
// successful read and no recorded failure, so the next process's start pass reads it if this
// process stops first.
func (i *Importer) Saved(project, repo, branch string) {
	if !i.HasApp() {
		return
	}
	i.recordEvent(EnabledSource{Project: project, Repo: repo}, branch, eventSave)
}

func (i *Importer) markDue(ctx context.Context, repo, branch string) ([]EnabledSource, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markDueTimeout)
	defer cancel()
	rows, err := i.store.Pool.Query(ctx, `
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

func (i *Importer) recordEvent(source EnabledSource, branch, event string) {
	key := syncKey(source.Project, source.Repo)
	i.pushMu.Lock()
	defer i.pushMu.Unlock()
	pending, running := i.pushes[key]
	if !running {
		if !i.running.Begin(1) {
			eventLogger(source, branch, event).Warn(eventRefusedMessage)
			return
		}
		pending = &pushedSource{}
		i.pushes[key] = pending
		go i.importEvents(source)
	}
	pending.branch, pending.event = branch, event
	pending.at = append(pending.at, time.Now())
}

func (i *Importer) importEvents(source EnabledSource) {
	defer i.running.Done()
	key := syncKey(source.Project, source.Repo)
	owner := githubrate.WithCaller(i.owner, string(githubreads.ArchitectureImport))
	tries := 0
	for {
		i.pushMu.Lock()
		pending := i.pushes[key]
		newest, branch, event := pending.at[len(pending.at)-1], pending.branch, pending.event
		i.pushMu.Unlock()
		after := newest
		if tries > 0 {
			after = time.Now()
		}
		synced, servedAt, err := i.syncAfter(owner, source.Project, source.Repo, after)
		if i.afterPushSync != nil {
			i.afterPushSync()
		}
		if tries < pushRetries && transientGitHubFailure(err) && i.owner.Err() == nil {
			tries++
			eventLogger(source, branch, event).Info(importRetryMessage, "try", tries, "wait", i.retryWait, "error", err)
			wait := time.NewTimer(i.retryWait)
			select {
			case <-wait.C:
			case <-i.owner.Done():
				wait.Stop()
			}
			continue
		}
		tries = 0
		var refused *contentFailure
		read := err == nil || errors.Is(err, ErrNoSource) || errors.As(err, &refused)
		covered, uncovered, stopping, again := i.coverPushes(key, servedAt, read)
		switch {
		case err == nil:
			commit := ""
			if synced.LastCommit != nil {
				commit = *synced.LastCommit
			}
			eventLogger(source, branch, event).Info(importedAfterEventMessage, "commit", commit, "events", covered)
		case errors.Is(err, ErrNoSource), stopping:
		default:
			eventLogger(source, branch, event).Warn(importAfterEventFailedMessage, "events", covered, "error", err)
		}
		if uncovered > 0 {
			eventLogger(source, branch, event).Warn(eventsUncoveredMessage, "events", uncovered)
		}
		if !again {
			return
		}
	}
}

func transientGitHubFailure(err error) bool {
	var status *githubapp.StatusError
	var limited *githubapp.RateLimitError
	var unread *githubapp.ResponseReadError
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return err != nil || (errors.As(err, &status) && status.Status >= 500) || errors.As(err, &limited) ||
		errors.As(err, &unread) || errors.As(err, &network)
}

func eventLogger(source EnabledSource, branch, event string) *slog.Logger {
	return slog.With("project", source.Project,
		"repo", githubapp.ShownBody(source.Repo), "branch", githubapp.ShownBody(branch), "event", event)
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
