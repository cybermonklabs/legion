package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const windowRepairReads = 40

const windowGapAgeMargin = time.Hour

const (
	windowColdReadPeriods = int(time.Hour / WindowReconcileInterval)
	windowColdReadAge     = time.Hour
)

// WindowStream is the notification stream's identity, last sequence and retention age.
type WindowStream struct {
	ID      string
	LastSeq uint64
	MaxAge  time.Duration
}

// WindowConsumer reports whether a holder is bound to the delivery durable, its acknowledgement
// floor in the stream, and the number of messages still undelivered (Pending) or delivered but
// unacknowledged (AckPending). The floor tracks acknowledgements, not writes of event facts.
type WindowConsumer struct {
	Bound               bool
	AckFloor            uint64
	Pending, AckPending int
}

// WindowEventFeed reads the notification stream (WindowStream) and the delivery durable
// (WindowConsumer).
type WindowEventFeed interface {
	Stream(ctx context.Context) (WindowStream, error)
	Consumer(ctx context.Context) (WindowConsumer, error)
}

type windowFeedReader interface {
	NotificationStreamProgress(context.Context) (id string, lastSeq uint64, maxAge time.Duration, err error)
	DeliveryDurableProgress(context.Context) (bound bool, floor uint64, pending, ackPending int, err error)
}

type natsWindowFeed struct{ reader windowFeedReader }

func NewWindowEventFeed(reader windowFeedReader) WindowEventFeed {
	return natsWindowFeed{reader: reader}
}

func (f natsWindowFeed) Stream(ctx context.Context) (WindowStream, error) {
	id, lastSeq, maxAge, err := f.reader.NotificationStreamProgress(ctx)
	if err != nil {
		return WindowStream{}, fmt.Errorf("read the stream: %w", err)
	}
	return WindowStream{ID: id, LastSeq: lastSeq, MaxAge: maxAge}, nil
}

func (f natsWindowFeed) Consumer(ctx context.Context) (WindowConsumer, error) {
	bound, floor, pending, ackPending, err := f.reader.DeliveryDurableProgress(ctx)
	if err != nil {
		return WindowConsumer{}, fmt.Errorf("read the delivery durable: %w", err)
	}
	return WindowConsumer{Bound: bound, AckFloor: floor, Pending: pending, AckPending: ackPending}, nil
}

type caughtUpWindowFeed struct{}

func (caughtUpWindowFeed) Stream(context.Context) (WindowStream, error) {
	return WindowStream{ID: "caught-up", LastSeq: 1, MaxAge: 72 * time.Hour}, nil
}

func (caughtUpWindowFeed) Consumer(context.Context) (WindowConsumer, error) {
	return WindowConsumer{Bound: true, AckFloor: 1}, nil
}

// CaughtUpWindowEventFeed is a WindowEventFeed for a window whose events are all applied, for a
// test harness that delivers each event itself (mergewindowtest.Harness) and reconciles as
// production does, through Repair. No production caller builds it.
func CaughtUpWindowEventFeed() WindowEventFeed { return caughtUpWindowFeed{} }

// WithEventFeed has the repair pass read the stream at its start and the delivery durable when
// it records a repository. A bounded repair can advance read_at only if the durable counts as
// caught up (caughtUp). With no feed, every pass reads each repository whole, as Pass does.
func (r *WindowReconcile) WithEventFeed(feed WindowEventFeed) *WindowReconcile {
	r.events = feed
	return r
}

type windowEventsThrough struct {
	at  time.Time
	seq uint64
}

func (r *WindowReconcile) caughtUp(ctx context.Context, through *windowEventsThrough) bool {
	if through == nil || r.events == nil {
		return false
	}
	consumer, err := r.events.Consumer(ctx)
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the delivery durable", "error", err)
		return false
	}
	return consumer.Bound && (consumer.AckFloor >= through.seq || consumer.Pending == 0 && consumer.AckPending == 0)
}

// Repair is one repair pass over the repositories (sweep): each repository's cold start or slow
// reconcile where one is owed (windowColdStartOwed), and its repair otherwise. With no event feed
// it reads each repository whole.
func (r *WindowReconcile) Repair(ctx context.Context) error {
	return r.sweep(ctx, r.events == nil)
}

const windowGapKeep = 7 * 24 * time.Hour

func (r *WindowReconcile) sweep(ctx context.Context, complete bool) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	start := r.clock.Now()
	cost := windowPassCost{lane: githubapp.GraphQLBulk}
	var errs []error
	var through *windowEventsThrough
	var stream WindowStream
	if !complete {
		var err error
		if through, stream, err = r.startWindowEvents(ctx); err != nil {
			errs = append(errs, fmt.Errorf("read the window's events: %w", err))
		}
	}
	repos, err := r.repositoriesByAttempt(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("order merge window repositories: %w", err))
		repos = r.repos
	}
	colds := 0
	var files []string
	for i, full := range repos {
		if ctx.Err() != nil {
			r.logger.Info("dispatch: merge window repository read", "repo", full, "complete", false,
				"stage", "not started", "error", ctx.Err(), "wall", time.Duration(0))
			errs = append(errs, fmt.Errorf("merge window %s: not started: %w", full, ctx.Err()))
			continue
		}
		if err := deliverystore.RecordWindowReconcileAttempt(ctx, r.pool, full, i == 0); err != nil {
			errs = append(errs, fmt.Errorf("merge window %s: record attempt: %w", full, err))
		}
		whole := complete
		if !whole {
			if whole, err = r.windowColdStartOwed(ctx, full); err != nil {
				errs = append(errs, fmt.Errorf("merge window %s: read whether a cold start is owed: %w", full, err))
				continue
			}
		}
		readWhole, err := r.readRepository(ctx, full, whole, through, &cost)
		if readWhole {
			colds++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("merge window %s: %w", full, err))
		} else {
			files = append(files, full)
		}
	}
	caughtUp := false
	if !complete {
		var err error
		if caughtUp, err = r.finishWindowEvents(ctx, through, stream); err != nil {
			errs = append(errs, fmt.Errorf("record the window's events: %w", err))
		}
		if err := deliverystore.PruneWindowGaps(ctx, r.pool, windowGapKeep); err != nil {
			errs = append(errs, fmt.Errorf("forget old gaps: %w", err))
		}
	}
	if ctx.Err() == nil {
		if err := r.readBoundedStaleMergeability(ctx, &cost); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, r.readPassFiles(outer, start.Add(windowPassTimeout), files, &cost)...)
	r.logUnread(&cost)
	r.logger.Info("dispatch: merge window reconcile pass", "repositories", len(r.repos), "repair", !complete, "complete_reads", colds,
		"events_caught_up", caughtUp, "failed", len(errs),
		"queries", cost.queries, "points", cost.points, "open_pages", cost.openPages, "github_time", cost.github, "wait", cost.wait,
		"checks_unread", cost.checksUnread, "queue_entries_unread", cost.queueEntriesUnread,
		"heads_written", cost.headsWritten, "heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "missing_pull_aliases", cost.missingPullAliases,
		"files_read", cost.filesRead, "files_capped", cost.filesCapped, "files_failed", cost.filesFailed, "files_left", cost.filesLeft,
		"files_choosing", cost.filesChoosing, "files_longest", cost.filesLongest,
		"wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts())
	return errors.Join(errs...)
}

const windowUnknownReads = 3

func (r *WindowReconcile) windowColdStartOwed(ctx context.Context, full string) (bool, error) {
	return deliverystore.WindowColdStartOwed(ctx, r.pool, full, windowColdReadPeriods, windowColdReadAge, windowUnknownReads)
}

func (r *WindowReconcile) startWindowEvents(ctx context.Context) (*windowEventsThrough, WindowStream, error) {
	at, err := r.windowClock(ctx)
	if err != nil {
		return nil, WindowStream{}, err
	}
	stream, err := r.events.Stream(ctx)
	if err != nil {
		return nil, WindowStream{}, err
	}
	stored, err := deliverystore.ReadWindowEventStream(ctx, r.pool, consumernames.NotificationStream)
	if err != nil {
		return nil, stream, err
	}
	if stored != nil && *stored != "" && stream.ID != "" && *stored != stream.ID {
		gap := fmt.Sprintf("the stream %s was created again (identity %s, before %s)", consumernames.NotificationStream, stream.ID, *stored)
		r.logger.Error("dispatch: merge window: events may have been lost before the window applied them; each repository owes a cold start", "gap", gap)
		if err := recordWindowGap(ctx, r.pool, "", gap); err != nil {
			return nil, stream, err
		}
	}
	if err := deliverystore.WriteWindowEventStream(ctx, r.pool, consumernames.NotificationStream, stream.ID); err != nil {
		return nil, stream, err
	}
	return &windowEventsThrough{at: at, seq: stream.LastSeq}, stream, nil
}

func (r *WindowReconcile) finishWindowEvents(ctx context.Context, through *windowEventsThrough, stream WindowStream) (bool, error) {
	if through == nil {
		return false, nil
	}
	caughtUp := r.caughtUp(ctx, through)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return caughtUp, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	caughtUpAt, err := deliverystore.LockWindowEventStream(ctx, tx, consumernames.NotificationStream)
	if err != nil {
		return caughtUp, err
	}
	outage := !caughtUp && caughtUpAt != nil && stream.MaxAge > windowGapAgeMargin && through.at.Sub(*caughtUpAt) >= stream.MaxAge-windowGapAgeMargin
	if outage {
		gap := fmt.Sprintf("the delivery durable has not been caught up since %s, within %s of the stream's MaxAge %s", caughtUpAt.UTC().Format(time.RFC3339), windowGapAgeMargin, stream.MaxAge)
		r.logger.Error("dispatch: merge window: events may have been lost before the window applied them; each repository owes a cold start", "gap", gap)
		if err := recordWindowGap(ctx, tx, "", gap); err != nil {
			return caughtUp, err
		}
	}
	if err := deliverystore.FinishWindowEventStream(ctx, tx, consumernames.NotificationStream, caughtUp, through.at, outage); err != nil {
		return caughtUp, err
	}
	return caughtUp, tx.Commit(ctx)
}

func (r *WindowReconcile) repairPullRequests(ctx context.Context, repo windowRepo, checkMode bool, cost *windowPassCost) (bool, error) {
	due, more, err := r.windowRepairsDue(ctx, repo, checkMode)
	if err != nil || len(due) == 0 {
		return !more, err
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return false, err
	}
	readErr := r.readDirect(ctx, repo, due, cost)
	if err := r.endWindowRepairs(ctx, repo.full, due, started); err != nil {
		return false, errors.Join(readErr, err)
	}
	if readErr != nil {
		if _, limited := githubapp.AsRateLimit(readErr); limited || ctx.Err() != nil {
			return false, readErr
		}
		r.logger.Warn("dispatch: merge window: a repair read failed; the pull request stays owed", "repo", repo.full, "error", readErr)
		return false, nil
	}
	return !more, nil
}

func (r *WindowReconcile) windowRepairsDue(ctx context.Context, repo windowRepo, checkMode bool) ([]int, bool, error) {
	due, err := deliverystore.ReadWindowRepairsDue(ctx, r.pool, repo.full, slices.Contains(r.every, repo.full),
		windowNames(mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack, mergewindow.UnreadApprovalCheck),
		checkMode, mergewindow.UnreadApprovalCheck, r.approvalCheck.Name, windowRepairReads+1)
	if err != nil {
		return nil, false, err
	}
	if len(due) > windowRepairReads {
		return due[:windowRepairReads], true, nil
	}
	return due, false, nil
}

func (r *WindowReconcile) endWindowRepairs(ctx context.Context, repo string, numbers []int, started time.Time) error {
	return deliverystore.EndWindowRepairs(ctx, r.pool, repo, numbers, started, windowRepairMergeable)
}

func markWindowLostBaseMove(ctx context.Context, pool *store.Pool, repo, branch, prior string) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockWindowBase(ctx, tx, repo); err != nil {
		return false, err
	}
	still, err := deliverystore.LockWindowRepositoryBaseMatches(ctx, tx, repo, branch, prior)
	if err != nil || !still {
		return false, err
	}
	if _, err := markWindowBaseForcePush(ctx, tx, windowEnvelope{repo: repo, p: map[string]string{}}, branch); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func markWindowOwedBaseMoves(ctx context.Context, pool *store.Pool, repo string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	refs, err := deliverystore.LockWindowOwedBaseMoves(ctx, tx, repo)
	if err != nil || len(refs) == 0 {
		return err
	}
	for _, ref := range refs {
		if _, err := markWindowBaseForcePush(ctx, tx, windowEnvelope{repo: repo, p: map[string]string{}}, ref); err != nil {
			return err
		}
	}
	if err := deliverystore.DeleteWindowOwedBaseMoves(ctx, tx, repo, refs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
