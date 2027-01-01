//go:build testhooks

package delivery

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type windowHooks struct {
	waiting          func(at time.Time, ok bool)
	waitingReadiness func()
	fileChoosing     func()
}

func (h *windowHooks) passLoopHooks() duty.WokenHooks { return duty.WokenHooks{Waiting: h.waiting} }

func (h *windowHooks) hearReadinessRests(loop *duty.WokenLoop, c clock.Clock) {
	if h.waitingReadiness == nil {
		return
	}
	var rest time.Time
	pass := loop.Pass
	loop.Pass = func(ctx context.Context) time.Time {
		next := pass(ctx)
		rest = time.Time{}
		if next.Equal(c.Now().Add(windowReadinessRetry)) {
			rest = next
		}
		return next
	}
	loop.Waiting = func(at time.Time, ok bool) {
		if !ok || !rest.IsZero() && at.Equal(rest) {
			h.waitingReadiness()
		}
	}
}

func (h *windowHooks) runBeforeFileChoice() {
	if h.fileChoosing != nil {
		h.fileChoosing()
	}
}

// WithClock sets the clock that the window's reads are timed by.
func (r *WindowReconcile) WithClock(c clock.Clock) *WindowReconcile {
	r.clock = c
	return r
}

// ReadAt is ctx for a window read made now, by the clock of r.
func (r *WindowReconcile) ReadAt(ctx context.Context) context.Context {
	return withWindowReadAt(ctx, r.clock.Now())
}

// RecordEnvelope is RecordWindowEnvelope for the repositories of r, read now by its clock.
func (r *WindowReconcile) RecordEnvelope(ctx context.Context, payload string) (bool, error) {
	return RecordWindowEnvelope(r.ReadAt(ctx), r.pool, r.repos, payload)
}

// CaughtUp gives r a feed whose events are all applied (CaughtUpWindowEventFeed).
func (r *WindowReconcile) CaughtUp() *WindowReconcile {
	return r.WithEventFeed(CaughtUpWindowEventFeed())
}

// SweepGitHubReadinessForTest runs one GitHub readiness sweep.
func (r *WindowReconcile) SweepGitHubReadinessForTest(ctx context.Context) error {
	return r.sweepGitHubReadiness(ctx)
}

func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	if err := r.sweepMergedReviewChecks(ctx); err != nil {
		return err
	}
	for _, repo := range r.readiness {
		if _, err := r.readGitHubReadinessScope(ctx, windowReadinessScope{repo: repo}, "test census"); err != nil {
			return err
		}
	}
	return nil
}

// ApplyWindowEnvelopeForTest applies a GitHub envelope through the window intake.
func ApplyWindowEnvelopeForTest(ctx context.Context, pool *store.Pool, repo string, envelope *contracts.Envelope) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return err
	}
	intake := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo}}
	return intake.applyWindow(ctx, envelope, flatPayload(fields), fields)
}

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push. A head's active checks come from the selected
// CI record. Intake uses applyWindow to record source facts and journal rows in one transaction.
//
// A pr event that applies, and every review the window records, touches the pull request's facts
// row (writeWindowFacts), so its updated_at is the time of the newest event and a reconcile read
// that began before it writes nothing over it (WindowReconcile). A row an event creates has its
// state unread until an event or a read gives its draft flag: a review says nothing of it.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	var wrote bool
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		wrote, err = recordWindowFields(withWindowReadAt(ctx, windowObservedAt(ctx)), tx, repos, flatPayload(fields), fields)
		return err
	})
	return wrote, err
}

// RecordWindowEvents journals an envelope without writing facts or claiming delivery.
// Intake writes all three in one transaction. When event CI serves, required checks
// are journalled by the CI intake, not from legacy settlements.
func RecordWindowEvents(ctx context.Context, pool *store.Pool, github *githubapp.Client, repos []string, p map[string]string, fields map[string]json.RawMessage, formerBase string, legacy ...CIRecords) error {
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok {
		return nil
	}
	queueAt := windowQueueMoveAt(ctx, github, slog.Default(), windowSource{repo: repo, p: p, fields: fields})
	var ci CIRecords
	if len(legacy) > 0 {
		ci = legacy[0]
	}
	runs, err := windowLegacyCheckRuns(ctx, pool, repo, ci, slog.Default(), p, fields)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	journal, err := windowJournal(ctx, tx, runs, windowEnvelope{repo: repo, p: p, fields: fields}, formerBase, queueAt)
	if err != nil {
		return err
	}
	for _, event := range journal {
		if err := writeWindowEvent(ctx, tx, repo, event); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

type caughtUpWindowFeed struct{}

func (caughtUpWindowFeed) Stream(context.Context) (WindowStream, error) {
	return WindowStream{ID: "caught-up", LastSeq: 1, MaxAge: 72 * time.Hour}, nil
}

func (caughtUpWindowFeed) Consumer(context.Context) (WindowConsumer, error) {
	return WindowConsumer{Bound: true, AckFloor: 1}, nil
}

// CaughtUpWindowEventFeed is a WindowEventFeed for a window whose events are all applied, for a test
// that records each event itself and reconciles as production does, through Sweep.
func CaughtUpWindowEventFeed() WindowEventFeed { return caughtUpWindowFeed{} }

// RefreshRepositoryBranches is one pass over the repositories whose default branch or GitHub id is
// due a read, or whose finished pull requests are still owed the answer of a changed default branch.
// It lasts at most repositoryBranchPassLimit, and at most repositoryBranchDelayLimit more for the
// last wait that it stores. A repository with no recorded id goes first until it fails, and then the
// one that has waited longest. One whose read fails, or the write of what that read answered, waits
// before its next read. A newer record of the branch by another process ends the wait of a failed
// read, since the App then sees the repository, and leaves that of a failed write. Where the time of
// the pass is over, only its first repository stores that wait: the end of the pass says nothing
// about a later one, which keeps its place, so no repository can be the first of every pass and none
// loses its turn to the ones before it.
//
// The corrections that a repository still owes need no answer of GitHub, so neither a failed read nor
// its wait holds them back. Where one of them fails, the next pass tries it again.
func RefreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
	return refreshRepositoryBranches(ctx, pool, broker, client, "")
}
