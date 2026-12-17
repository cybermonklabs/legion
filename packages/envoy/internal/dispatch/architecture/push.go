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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every line push.go logs: each message is held once, here, for the code and the tests alike.
const (
	pushAfterCloseMessage = "dispatch architecture: a push reached the importer after it began to close; this process imports nothing for it, and a source on that repository and branch, if any, is imported again at its next five-minute pass"
	// pushRefusedMessage is recordPush's WARN line for a push of a source whose worker the count
	// refused, because Close had begun.
	pushRefusedMessage = "dispatch architecture: a push reached the importer after it began to close; this process does not import the source for it, and the source is imported again at its next five-minute pass"
	// importedAfterPushMessage is a push worker's INFO line for each import it made.
	importedAfterPushMessage = "dispatch architecture: imported after a push"
	// importAfterPushFailedMessage is a push worker's WARN line for each import that failed while
	// the process ran.
	importAfterPushFailedMessage = "dispatch architecture: import after a push failed"
	// pushesUncoveredMessage is a push worker's WARN line for the pushes no import covered before
	// the process stopped.
	pushesUncoveredMessage = "dispatch architecture: the process stopped before an import covered these pushes; the next process's five-minute import repairs them"
	// markDueFailedMessage is readAtNextPass's WARN line for a write that failed: the sources of a
	// push no import covered then wait for syncCover, not for the next pass.
	markDueFailedMessage = "dispatch architecture: the sources of a push no import covered could not be marked for the next five-minute import; each is imported again once an hour has passed since its last successful sync"
	// markDueHeldMessage is readAtNextPass's INFO line for a try of its write that a source row
	// another transaction holds refused, before it waits for that row and writes again.
	markDueHeldMessage = "dispatch architecture: the mark of a push's sources for the next import found a source row held; waiting for it outside the write"
)

// markDueTimeout bounds readAtNextPass's write, its waits for a held row included, which can run
// as the process stops: long beside an update of a few rows, and short beside the delivery
// intakes' 15-second stop budget, so a database that hangs holds neither the importer's Close nor
// an intake's handler for long.
const markDueTimeout = 5 * time.Second

// markDueStatement clears the recorded success of every enabled source on a repository ($1) and
// branch ($2).
const markDueStatement = `
	update architecture_sources set succeeded_at = null
	where enabled and lower(repo) = lower($1) and branch = $2`

// pushedSource is the pushes of one source that no import has covered yet. Its entry in
// Importer.pushes exists exactly while the source's push worker runs: a push that finds the entry
// is that worker's to cover, and a push that finds none starts a worker.
type pushedSource struct {
	branch string
	// at holds when each push not yet covered was recorded, oldest first. Each is stamped under
	// Importer.pushMu, so they are in order.
	at []time.Time
}

// Pushed starts an import of every enabled source, of every project, on repo and branch: a push
// of branch to repo as GitHub's push event names them. repo is `owner/name` in GitHub's case, and
// it matches a stored repository whatever the case, because a stored one is lower-cased; branch is
// the name without `refs/heads/`, and it matches exactly, because a git branch name is
// case-sensitive. A disabled source is not imported, as the five-minute import does not import it.
//
// Pushed records the push against each such source and returns without waiting for an import.
// The source's push worker, started when none runs, joins or starts an import whose head lookup
// was issued after the push, and looks again until no push it holds is newer than its last
// import's head lookup. So the pushes that arrive while an import runs, after its head lookup,
// start one more import between them, and a push that arrives before an import's head lookup is
// covered by that import and starts none: the rule Sync gives a caller.
//
// A nil importer and an importer with no App credentials start nothing and answer nil, with no
// line: architecture.Run logs once, as it starts, that the importer is idle. One whose Close has
// begun starts nothing either and answers nil before it reads a source, and logs one WARN line
// naming repo and branch (pushAfterCloseMessage). All Pushed knows there is that this process
// imports nothing for the push: it marks a source on that repository and branch, if there is one,
// for the next five-minute import of whichever process runs it (readAtNextPass). Shutdown closes
// the importer before it waits for the intakes (cmd/dispatch/shutdown.go), so every push of a
// branch an intake hands over during that wait logs the line, a push to a repository no source is
// on included. A failed read of the sources is the error. The line and the error show repo and
// branch as githubapp.ShownBody shows them, because both are GitHub's text. The read is on the
// pool, so ctx must hold no connection of it.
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

// readAtNextPass clears the recorded success of every enabled source on repo and branch, so the
// next pass of any process reads it (ListDue): a push of the branch reached this process, and no
// import covered it, because the process dropped it as it stopped or because the import it started
// failed, and the source's last successful sync does not cover it. The intake acknowledged the
// envelope and GitHub saw the delivery succeed, so neither NATS nor the webhook redelivery sweep
// brings the push back. The write runs on a context of its own, bounded by markDueTimeout, since
// the importer's own is cancelled as the process stops; the pool closes only after the importer
// and the intakes have stopped (cmd/dispatch/shutdown.go). A failed write is logged
// (markDueFailedMessage).
//
// An import's write holds its source's row from its transaction's start (lockSourceRow,
// lockProjectSources), so the update is a try (store.TryWrite, lock_timeout 1 ms): a held row rolls
// it back, logs markDueHeldMessage at INFO, waits for that row outside any transaction
// (store.Pool.WaitForRefusedTry) and writes again, within markDueTimeout all told.
func (i *Importer) readAtNextPass(repo, branch string) {
	ctx, cancel := context.WithTimeout(context.Background(), markDueTimeout)
	defer cancel()
	for {
		err := i.markDue(ctx, repo, branch)
		if errors.Is(err, store.ErrRowsBusy) {
			slog.Info(markDueHeldMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch), "error", err)
			refused, waitErr := i.store.Pool.WaitForRefusedTry(ctx, err)
			if refused && waitErr == nil {
				continue
			}
			if waitErr != nil {
				err = waitErr
			}
		}
		if err != nil {
			slog.Warn(markDueFailedMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch), "error", err)
		}
		return
	}
}

// markDue is one attempt of readAtNextPass's write: markDueStatement as a try, in a transaction of
// its own that it commits, or rolls back where the try was refused.
func (i *Importer) markDue(ctx context.Context, repo, branch string) error {
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.TryWrite(ctx, tx, markDueStatement, repo, branch); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recordPush records a push of branch against source, now, and starts the source's push worker
// when none runs, and answers whether it recorded the push. The worker is counted in i.running
// before its goroutine starts, so Close waits for it; when the count refuses it, because Close has
// begun, no worker starts and nothing is recorded, and one WARN line names the source and branch
// (pushRefusedMessage): this process does not import the source for the push, and Pushed marks
// the source for its next five-minute import, by whichever process runs it (readAtNextPass). A
// push that finds the worker running is that worker's, which names it if the process stops first
// (importPushes).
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

// importPushes is the push worker of source, whose entry in i.pushes is under its syncKey. It
// runs on i.owner, as a flight does, because the caller that handed the push over does not wait
// for the import. Each round reads the newest push the entry holds, imports the source as a caller
// of Sync that asked at that push's moment, and drops every push the import covered
// (coverPushes). The worker starts another round while a push is left, and returns when none is,
// and when the process is stopping. A source deleted since the push answers ErrNoSource, which
// covers the pushes as any answer does while the process runs, so the worker returns, unless a
// push recorded after that answer names the source again (a source added again under the same
// project and repository), which it then imports. A flight the worker starts counts its calls to
// GitHub under the architecture import's caller kind (githubreads.ArchitectureImport), the kind
// the leased pass's own calls count under, since it is the same import; it records no attempt,
// as only a leased pass does.
//
// One INFO line is logged for each import and one WARN line for each failed one, and a failed one
// marks the source for the next five-minute import of any process (readAtNextPass): an import
// that failed at GitHub recorded its failure on the source row, which already leaves the source
// due, but one that failed on the database recorded nothing. A worker that returns because the
// process is stopping, with pushes no completed import covered (coverPushes says which answers
// cover none), logs one WARN line naming the source, its branch and how many pushes, marks the
// source for the next five-minute import of any process, which repairs them, and logs no failure
// line, since the error may be the stop's own.
// Whether the process is stopping is read once, by coverPushes under i.pushMu, and the lines
// follow that one reading: read again here, a Close that began after coverPushes counted a failed
// import's pushes as covered would skip the failure line as well, and nothing would be logged of
// an import that failed while the process ran.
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
		covered, uncovered, stopping, again := i.coverPushes(key, servedAt, err == nil || errors.Is(err, ErrNoSource))
		switch {
		case err == nil:
			commit := ""
			if synced.LastCommit != nil {
				commit = *synced.LastCommit
			}
			pushLogger(source, branch).Info(importedAfterPushMessage, "commit", commit, "pushes", covered)
		case errors.Is(err, ErrNoSource), stopping:
			// A deleted source has nothing to import, and a stopping process reports what it
			// left below rather than the error, which may be the stop's own.
		default:
			pushLogger(source, branch).Warn(importAfterPushFailedMessage, "pushes", covered, "error", err)
			i.readAtNextPass(source.Repo, branch)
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

// coverPushes drops from key's entry every push recorded no later than servedAt, the moment the
// import just answered was served at, and answers how many it dropped. When no push is left, it
// removes the entry and answers that the worker returns. It reads once whether the process is
// stopping and answers that reading as stopping, which the worker's lines follow (importPushes).
// When the process is stopping it removes the entry too, whatever is left, and answers that the
// worker returns, beside how many pushes no completed import covered: those left, or, where whole
// is false, every push the entry held.
//
// whole reports that the import's answer was not cut short: the import answered nil, or
// ErrNoSource, which imported nothing but is the whole answer of a source that is gone. Any other
// error answered while the process stops may be Close's cancel, and such an answer covers no
// push. A flight that Close cut short, or one whose begin the count refused because Close had
// begun (flight), answers its startedAt or its head lookup's moment beside the cancel error, and
// syncAfter can hand the worker that answer, whose moment is no earlier than the newest push the
// worker read, so it would cover that push and every one before it although nothing was recorded.
// The worker's own wait, syncAfter on i.owner, answers a zero time when i.owner is already done
// as it is called or ends before the flight answers, which covers no push in any case. While the
// process runs whole changes nothing: a failed import's answer covers pushes as any answer does.
//
// The decision and a push's record (recordPush) are both taken under i.pushMu, so a push recorded
// after it finds no entry and starts a worker of its own, or, once Close has begun, is named by
// recordPush: no push falls between a worker's last look and its exit.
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
