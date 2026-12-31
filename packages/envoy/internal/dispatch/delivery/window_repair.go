package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const windowRepairReads = 40

const windowGapAgeMargin = time.Hour

const (
	windowLeftBound      = "repairs_past_bound"
	windowLeftFailed     = "repair_read_failed"
	windowLeftCodeOwners = "codeowners_unread"
	windowLeftEvents     = "events_behind"
)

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
		if _, err := duty.ExecFenced(ctx, r.pool, `
			insert into merge_window_reconcile_attempts (repo, attempted_at, first_at)
			values ($1, clock_timestamp(), case when $2 then clock_timestamp() end)
			on conflict (repo) do update set attempted_at = excluded.attempted_at,
				first_at = case when $2 then excluded.first_at else merge_window_reconcile_attempts.first_at end`, full, i == 0); err != nil {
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
		if _, err := duty.ExecFenced(ctx, r.pool, `delete from merge_window_event_gaps where recorded_at < clock_timestamp() - $1::interval`, windowGapKeep); err != nil {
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
	var cold bool
	err := r.pool.QueryRow(ctx, `
		select coalesce((select w.complete_read_at is null
				or exists (select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo) and g.recorded_at >= w.complete_read_at)
				or coalesce(w.base_moved_at >= w.complete_read_at, false)
				or (w.mergeable_unknown_reads between 1 and $4 and w.mergeable_unknown_base is not distinct from w.base_sha)
				or w.repair_passes + 1 >= $2
				or coalesce(w.complete_read_at <= clock_timestamp() - $3::interval, false)
			from merge_window_repositories w where w.repo = $1), true)`,
		full, windowColdReadPeriods, windowColdReadAge, windowUnknownReads).Scan(&cold)
	return cold, err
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
	var stored *string
	switch err := r.pool.QueryRow(ctx, `select stream_id from merge_window_event_stream where stream = $1`, consumernames.NotificationStream).Scan(&stored); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, stream, err
	}
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return nil, stream, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if stored != nil && *stored != "" && stream.ID != "" && *stored != stream.ID {
		gap := fmt.Sprintf("the stream %s was created again (identity %s, before %s)", consumernames.NotificationStream, stream.ID, *stored)
		r.logger.Error("dispatch: merge window: events may have been lost before the window applied them; each repository owes a cold start", "gap", gap)
		if err := recordWindowGap(ctx, tx, "", gap); err != nil {
			return nil, stream, err
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into merge_window_event_stream (stream, stream_id) values ($1, $2)
		on conflict (stream) do update set stream_id = excluded.stream_id`, consumernames.NotificationStream, stream.ID); err != nil {
		return nil, stream, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, stream, err
	}
	return &windowEventsThrough{at: at, seq: stream.LastSeq}, stream, nil
}

func (r *WindowReconcile) finishWindowEvents(ctx context.Context, through *windowEventsThrough, stream WindowStream) (bool, error) {
	if through == nil {
		return false, nil
	}
	caughtUp := r.caughtUp(ctx, through)
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return caughtUp, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var caughtUpAt *time.Time
	if err := tx.QueryRow(ctx, `select caught_up_at from merge_window_event_stream where stream = $1 for update`, consumernames.NotificationStream).Scan(&caughtUpAt); err != nil {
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
	if _, err := tx.Exec(ctx, `
		update merge_window_event_stream set caught_up_at = case when $2 then $3::timestamptz when $4 then null else caught_up_at end
		where stream = $1`, consumernames.NotificationStream, caughtUp, through.at, outage); err != nil {
		return caughtUp, err
	}
	return caughtUp, tx.Commit(ctx)
}

func (r *WindowReconcile) repairPullRequests(ctx context.Context, repo windowRepo, checkMode bool, cost *windowPassCost) ([]string, error) {
	due, more, err := r.windowRepairsDue(ctx, repo, checkMode)
	var left []string
	if more {
		left = append(left, windowLeftBound)
	}
	if err != nil || len(due) == 0 {
		return left, err
	}
	owed, err := r.owedWindowRepairs(ctx, repo.full, due)
	if err != nil {
		return left, err
	}
	readErr := r.readDirect(ctx, repo, due, cost)
	if err := r.endWindowRepairs(ctx, repo.full, owed); err != nil {
		return left, errors.Join(readErr, err)
	}
	if readErr != nil {
		if _, limited := githubapp.AsRateLimit(readErr); limited || ctx.Err() != nil {
			return left, readErr
		}
		r.logger.Warn("dispatch: merge window: a repair read failed; the pull request stays owed", "repo", repo.full, "error", readErr)
		left = append(left, windowLeftFailed)
	}
	return left, nil
}

func (r *WindowReconcile) windowRepairsDue(ctx context.Context, repo windowRepo, checkMode bool) ([]int, bool, error) {
	statement := `
		with due as (
			select number, 0 as rank, owed_at from merge_window_repairs where repo = $1
			union all
			select h.number, 1, null from pull_request_heads h join pull_request_window_facts f on f.repo = $1 and f.number = h.number
				where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha <> h.head_sha
			union all
			select h.number, 1, null from pull_request_heads h
				where $2 and lower(h.repo) = lower($1) and h.state = 'open'
					and not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = h.number)
			union all
			select number, 1, null from pull_request_window_facts where repo = $1 and unread && $3::text[]`
	args := []any{repo.full, slices.Contains(r.every, repo.full),
		windowNames(mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack, mergewindow.UnreadApprovalCheck)}
	if checkMode {
		statement += `
			union all
			select number, 1, null from (` + windowCheckModeSelect("$4", "$5") + `) arms`
		args = append(args, mergewindow.UnreadApprovalCheck, r.approvalCheck.Name)
	}
	statement += `
		)
		select number from due
		where not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = due.number and h.state <> 'open')
		group by number
		order by min(rank), min(owed_at) nulls last, number
		limit $` + fmt.Sprint(len(args)+1)
	rows, err := r.pool.Query(ctx, statement, append(args, windowRepairReads+1)...)
	if err != nil {
		return nil, false, err
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, false, err
	}
	if len(due) > windowRepairReads {
		return due[:windowRepairReads], true, nil
	}
	return due, false, nil
}

type windowRepairsOwed struct {
	at      time.Time
	numbers []int
	owedAt  []time.Time
}

func (r *WindowReconcile) owedWindowRepairs(ctx context.Context, repo string, numbers []int) (windowRepairsOwed, error) {
	var owed windowRepairsOwed
	err := r.pool.QueryRow(ctx, `
		select clock_timestamp(), array_agg(number), array_agg(owed_at)
		from merge_window_repairs where repo = $1 and ($2::int[] is null or number = any($2))`,
		repo, numbers).Scan(&owed.at, &owed.numbers, &owed.owedAt)
	return owed, err
}

func (r *WindowReconcile) endWindowRepairs(ctx context.Context, repo string, owed windowRepairsOwed) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		delete from merge_window_repairs d using unnest($2::int[], $3::timestamptz[]) as read(number, owed_at)
		where d.repo = $1 and d.number = read.number and d.owed_at = read.owed_at
			and exists (select from pull_request_window_facts f where f.repo = d.repo and f.number = d.number and f.mergeable_read_at >= $4
				and (d.reason <> $5 or f.mergeable_head = f.head_sha
					or f.conflicting_head = f.head_sha and f.conflicting_base_ref = f.stack_base))`,
		repo, owed.numbers, owed.owedAt, owed.at, windowRepairMergeable)
	return err
}

func markWindowLostBaseMove(ctx context.Context, pool *store.Pool, repo, branch, prior string, priorMovedAt *time.Time) (bool, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockWindowBase(ctx, tx, repo); err != nil {
		return false, err
	}
	var still bool
	if err := tx.QueryRow(ctx, `
		select coalesce((select default_branch = $2 and base_sha = $3 and base_moved_at is not distinct from $4::timestamptz
			from merge_window_repositories where repo = $1 for update), false)`,
		repo, branch, prior, priorMovedAt).Scan(&still); err != nil || !still {
		return false, err
	}
	if _, err := markWindowBaseForcePush(ctx, tx, repo, branch, nil, false, false); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func markWindowOwedBaseMoves(ctx context.Context, pool *store.Pool, repo string) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, `
		select base_ref, uncertain or coalesce(pushed_owed_at = owed_at and uncertain_pushed_at is not null, false), not uncertain,
			case when pushed_owed_at = owed_at then nullif(uncertain_pushed_at, '-infinity') end,
			case when pushed_owed_at = owed_at then nullif(rewrite_pushed_at, '-infinity') end
		from merge_window_base_moves_owed where repo = $1 order by base_ref for update`, repo)
	if err != nil {
		return err
	}
	type owedMove struct {
		ref                      string
		uncertain, rewritten     bool
		uncertainAt, rewrittenAt *time.Time
	}
	moves, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedMove, error) {
		var move owedMove
		return move, row.Scan(&move.ref, &move.uncertain, &move.rewritten, &move.uncertainAt, &move.rewrittenAt)
	})
	if err != nil || len(moves) == 0 {
		return err
	}
	refs := make([]string, len(moves))
	for i, move := range moves {
		if move.uncertain {
			if _, err := markWindowBaseForcePush(ctx, tx, repo, move.ref, move.uncertainAt, true, false); err != nil {
				return err
			}
		}
		if move.rewritten {
			older := move.uncertain && move.uncertainAt == nil && move.rewrittenAt != nil
			if _, err := markWindowBaseForcePush(ctx, tx, repo, move.ref, move.rewrittenAt, false, older); err != nil {
				return err
			}
		}
		refs[i] = move.ref
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_base_moves_owed where repo = $1 and base_ref = any($2)`, repo, refs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
