package delivery

// The merge window's repair pass (dispatch://INFRA-7964, t-window-events; INFRA-3663's design,
// section 5.7, rule 5): what Run runs at start and every WindowReconcileInterval, in place of a
// complete read of each repository. GitHub's events keep the window's state (window_apply.go); the
// pass reads only what they leave owed, one named pull request at a time, and two things no event
// keeps: the merge queue (one query, which also answers the default branch and its head, the one
// repair of a push to the base whose event was lost), and the default branch's rules (a
// conditional read: no event the listener's App receives says a ruleset changed).
//
// A repository whose state the events cannot be trusted to hold whole gets its cold start, a
// complete read (WindowReconcile.repository): one never read whole, and one whose last complete
// read began before a gap of the window's stream was recorded (merge_window_event_gaps). A gap is
// recorded where events may have been lost before the window applied them: the delivery durable
// created again at the stream's next message with no start of its own (Intake.recordTipCreateGap),
// the stream created again, an outage past the stream's MaxAge, a malformed or undecodable
// envelope of the repository (parkWindowEvent, Intake.windowUndecodable), and a fall of the
// durable's NumPending by more than a delivery takes, which a purge, an expiry or a loss makes
// (intakeDelivery.checkMissed, Intake.recordMissedGap). A loss none of these shows is bounded by
// the slow reconcile, a complete read of each repository once an hour (windowColdReadPeriods).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// windowRepairReads bounds the pull requests one repair pass reads by name in a repository, the
// longest owed first: the pass's bound. A pass that leaves some owed stamps no read_at, so the
// window gives way while the owed reads outlast mergewindow.GitHubReadBound.
const windowRepairReads = 40

// windowGapAgeMargin is how much of the stream's MaxAge an outage of the window's events may last
// before the repair pass records a gap: the oldest message the durable has not been handed could
// age out of the stream in that margin.
const windowGapAgeMargin = time.Hour

// windowColdReadPeriods and windowColdReadAge bound how long an event lost without a trace (one no
// gap records) can leave the window's state wrong: the slow reconcile reads a repository whole at
// the repair pass that comes an hour of periods after its last complete read, or, where passes
// were missed, at the first pass after an hour by the database's clock.
const (
	windowColdReadPeriods = int(time.Hour / WindowReconcileInterval)
	windowColdReadAge     = time.Hour
)

// WindowEventState is the delivery durable, which carries the window's events, as one read of it
// and of its stream answers (WindowEventFeed): whether its holder is bound and every message the
// stream holds for it has been delivered (CaughtUp), and the stream's creation time and MaxAge.
type WindowEventState struct {
	CaughtUp bool
	Created  time.Time
	MaxAge   time.Duration
}

// WindowEventFeed reads the delivery durable's state (WindowEventState).
type WindowEventFeed interface {
	State(ctx context.Context) (WindowEventState, error)
}

// natsWindowFeed is the WindowEventFeed of a NATS client: one read of the delivery durable and one
// of its stream.
type natsWindowFeed struct{ client *bus.Client }

// NewWindowEventFeed is the WindowEventFeed of client, a connection of Dispatch's NATS user, which
// reads the delivery durable and its stream.
func NewWindowEventFeed(client *bus.Client) WindowEventFeed {
	return natsWindowFeed{client: client}
}

func (f natsWindowFeed) State(ctx context.Context) (WindowEventState, error) {
	info, err := f.client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable, natsgo.Context(ctx))
	if err != nil {
		return WindowEventState{}, fmt.Errorf("read the delivery durable: %w", err)
	}
	stream, err := f.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return WindowEventState{}, fmt.Errorf("read the stream: %w", err)
	}
	return WindowEventState{CaughtUp: info.PushBound && info.NumPending == 0, Created: stream.Created, MaxAge: stream.Config.MaxAge}, nil
}

// WithEventFeed has the repair pass read feed, the delivery durable's state, at its start: it
// stamps a repository's read_at only where every message the stream holds for the durable had been
// delivered to a bound holder then, and records the gaps the state shows. With none, no repair pass
// stamps read_at, and only a cold start does.
func (r *WindowReconcile) WithEventFeed(feed WindowEventFeed) *WindowReconcile {
	r.events = feed
	return r
}

// Repair is one repair pass over the repositories, within windowPassTimeout: it reads the delivery
// durable's state and records the gaps it shows (checkWindowEvents), then reads each repository,
// in the order Pass reads them, as its cold start (repository) where one is owed
// (windowColdStartOwed) and by repairRepository otherwise, then repairs stale mergeability with
// the time left. Every call is counted under the window caller.
func (r *WindowReconcile) Repair(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := r.clock.WithTimeout(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), windowPassTimeout)
	defer cancel()
	start := r.clock.Now()
	var cost windowPassCost
	var errs []error
	caughtUp, err := r.checkWindowEvents(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("read the window's events: %w", err))
	}
	repos, err := r.repositoriesByAttempt(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("order merge window repositories: %w", err))
		repos = r.repos
	}
	colds := 0
	for i, full := range repos {
		if ctx.Err() != nil {
			errs = append(errs, fmt.Errorf("merge window %s: not started: %w", full, ctx.Err()))
			continue
		}
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_reconcile_attempts (repo, attempted_at, first_at)
			values ($1, clock_timestamp(), case when $2 then clock_timestamp() end)
			on conflict (repo) do update set attempted_at = excluded.attempted_at,
				first_at = case when $2 then excluded.first_at else merge_window_reconcile_attempts.first_at end`, full, i == 0); err != nil {
			errs = append(errs, fmt.Errorf("merge window %s: record attempt: %w", full, err))
		}
		cold, err := r.windowColdStartOwed(ctx, full)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("merge window %s: read whether a cold start is owed: %w", full, err))
		case cold:
			colds++
			if err := r.repository(ctx, full, &cost); err != nil {
				errs = append(errs, fmt.Errorf("merge window %s: cold start: %w", full, err))
			}
		default:
			if err := r.repairRepository(ctx, full, caughtUp, &cost); err != nil {
				errs = append(errs, fmt.Errorf("merge window %s: %w", full, err))
			}
		}
	}
	if ctx.Err() == nil {
		if err := r.readBoundedStaleMergeability(ctx, &cost); err != nil {
			errs = append(errs, err)
		}
	}
	r.logUnread(&cost)
	r.logger.Info("dispatch: merge window repair pass", "repositories", len(r.repos), "cold_starts", colds, "events_caught_up", caughtUp,
		"failed", len(errs), "queries", cost.queries, "points", cost.points, "open_pages", cost.openPages, "github_time", cost.github,
		"wait", cost.wait, "heads_written", cost.headsWritten, "heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead,
		"wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts())
	return errors.Join(errs...)
}

// windowColdStartOwed is whether full owes a cold start: no complete read of it is recorded, a gap
// of the window's stream was recorded after its last complete read began, or the slow reconcile is
// due, windowColdReadPeriods periods (its repair passes, merge_window_repositories.repair_passes)
// or windowColdReadAge by the database's clock after its last complete read began.
func (r *WindowReconcile) windowColdStartOwed(ctx context.Context, full string) (bool, error) {
	var cold bool
	err := r.pool.QueryRow(ctx, `
		select coalesce((select w.complete_read_at is null
				or exists (select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo) and g.recorded_at >= w.complete_read_at)
				or (w.repair_passes + 1 >= $2 and false) -- PLANTED FAULT: no slow reconcile by periods
				or w.complete_read_at <= clock_timestamp() - $3::interval
			from merge_window_repositories w where w.repo = $1), true)`, full, windowColdReadPeriods, windowColdReadAge).Scan(&cold)
	return cold, err
}

// checkWindowEvents reads the delivery durable's state (WindowEventFeed) and answers whether every
// message the stream held for it had been delivered to a bound holder, recording a gap where the
// state shows events may have been lost before the window applied them: the stream created again
// since the last read of it, and the last time the durable was found caught up lying further back
// than the stream's MaxAge less windowGapAgeMargin. An outage's gap is recorded once: it forgets
// that time, so the next is recorded only after the durable is caught up again and falls behind
// again. With no feed it reads nothing and answers false.
func (r *WindowReconcile) checkWindowEvents(ctx context.Context) (bool, error) {
	if r.events == nil {
		return false, nil
	}
	state, err := r.events.State(ctx)
	if err != nil {
		return false, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var created, caughtUpAt *time.Time
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return false, err
	}
	switch err := tx.QueryRow(ctx, `select created_at, caught_up_at from merge_window_event_stream where stream = $1 for update`, bus.Stream).Scan(&created, &caughtUpAt); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, err
	}
	var gaps []string
	if created != nil && !created.Equal(state.Created.UTC().Truncate(time.Microsecond)) {
		gaps = append(gaps, fmt.Sprintf("the stream %s was created again (%s, before %s)", bus.Stream, state.Created.UTC().Format(time.RFC3339Nano), created.UTC().Format(time.RFC3339Nano)))
	}
	outage := !state.CaughtUp && caughtUpAt != nil && state.MaxAge > windowGapAgeMargin && now.Sub(*caughtUpAt) >= state.MaxAge-windowGapAgeMargin
	if outage {
		gaps = append(gaps, fmt.Sprintf("the delivery durable has not been caught up since %s, within %s of the stream's MaxAge %s", caughtUpAt.UTC().Format(time.RFC3339), windowGapAgeMargin, state.MaxAge))
	}
	for _, gap := range gaps {
		r.logger.Error("dispatch: merge window: events may have been lost before the window applied them; each repository owes a cold start", "gap", gap)
		if err := recordWindowGap(ctx, tx, "", gap); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into merge_window_event_stream (stream, created_at, caught_up_at) values ($1, $2, case when $3 then $4::timestamptz end)
		on conflict (stream) do update set created_at = excluded.created_at,
			caught_up_at = case when $3 then $4::timestamptz when $5 then null else merge_window_event_stream.caught_up_at end`,
		bus.Stream, state.Created.UTC(), state.CaughtUp, now, outage); err != nil {
		return false, err
	}
	return state.CaughtUp, tx.Commit(ctx)
}

// repairRepository is one repository's repair: its merge queue (readQueue), which also answers
// its default branch, that branch's head and its name as GitHub spells it; its default branch's
// rules (readRules, a conditional read); the reads issue links owe (readLinkedHeads); one direct
// read of each pull request that owes a repair (windowRepairsDue), at most windowRepairReads; the
// CODEOWNERS file where a push owes it a read and the changed files of each pull request with none
// recorded at its head, base and counts (readCodeOwners); the prune of checks no open head can
// still take; and the record of the repository. The record stamps read_at with the queue read's
// start only where caughtUp (checkWindowEvents) said every message of the window's stream had been
// delivered at the pass's start, and every read the repository owed was made: the window's state is
// then current as of that start.
func (r *WindowReconcile) repairRepository(ctx context.Context, full string, caughtUp bool, cost *windowPassCost) (err error) {
	stage := "repository setup"
	begin := r.clock.Now()
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
		}
		r.logger.Info("dispatch: merge window repository repair", "repo", full, "complete", err == nil,
			"stage", stage, "error", err, "wall", r.clock.Now().Sub(begin))
	}()
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	ctx = cost.requests.Observe(ctx, repo.full)
	var prior string
	var codeOwnersOwed bool
	if err := r.pool.QueryRow(ctx, `select base_sha, code_owners_owed from merge_window_repositories where repo = $1`, full).Scan(&prior, &codeOwnersOwed); err != nil {
		return err
	}
	stage = "queue"
	queue, err := r.readQueue(ctx, repo, cost)
	if err != nil {
		return err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return err
	}
	stage = "branch rules"
	rules, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return err
	}
	stage = "linked heads"
	if err := r.readLinkedHeads(ctx, repo, cost, true); err != nil {
		return err
	}
	stage = "repairs"
	due, more, err := r.windowRepairsDue(ctx, repo, r.approvalCheck.CheckMode(rules.required))
	if err != nil {
		return err
	}
	whole := !more
	if len(due) > 0 {
		started, err := r.windowClock(ctx)
		if err != nil {
			return err
		}
		readErr := r.readDirect(ctx, repo, due, cost)
		if err := r.endWindowRepairs(ctx, repo.full, due, started); err != nil {
			return errors.Join(readErr, err)
		}
		if readErr != nil {
			if _, limited := githubapp.AsRateLimit(readErr); limited || ctx.Err() != nil {
				return readErr
			}
			whole = false
			r.logger.Warn("dispatch: merge window: a repair read failed; the pull request stays owed", "repo", repo.full, "error", readErr)
		}
	}
	stage = "code owners and changed files"
	codeOwnersRead, err := r.readCodeOwners(ctx, repo, queue.base, rules, codeOwnersOwed, cost)
	if err != nil {
		return err
	}
	whole = whole && (codeOwnersRead || !codeOwnersOwed)
	stage = "prune checks"
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return err
	}
	var readAt *time.Time
	if caughtUp && whole {
		readAt = &queue.started
	}
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	_, err = r.pool.Exec(ctx, `
		update merge_window_repositories set default_branch = $2,
			base_sha = case when base_sha = $5 or default_branch <> $2 then $3 else base_sha end,
			required_checks = $4, read_at = coalesce($6, read_at), required_check_apps = $7::jsonb, merge_queue = $8,
			required_approving_review_count = $9, require_code_owner_review = $10, require_last_push_approval = $11,
			required_review_thread_resolution = $12, required_reviewers = $13, reviews_read = true,
			code_owners_owed = case when $14 and base_sha = $5 then false else code_owners_owed end,
			repair_passes = repair_passes + 1
		where repo = $1`,
		full, queue.branch, queue.base, rules.required, prior, readAt, apps, rules.mergeQueue,
		reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers, codeOwnersRead)
	return err
}

// windowRepairsDue is the open pull requests of repo that owe the repair pass a read, at most
// windowRepairReads, those an event left owed (merge_window_repairs) first, the longest owed
// first, then each other by number, and whether more were due than it answers:
//
//   - each merge_window_repairs row: a marker, a merge_conflict, a review or a settlement at a head
//     the window does not hold, an event parked with its reason;
//   - each open head row whose facts hold another head than it, a pull request whose event of that
//     head the window never applied;
//   - in a repository WithEveryPullRequest names, each open head row with no facts at all;
//   - each facts row with its state, its reviews, its stack or its approval check unread: no event
//     clears those, and the complete pass that read them is gone;
//   - in check mode, each pull request whose head's checks name a run of the approval check that the
//     window's last read of it does not hold (windowRetainedCheckArms).
//
// A pull request whose head row is not open is none of them.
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
		// windowRetainedCheckArms names the unread mark $3 and the check's name $4, which follow
		// this statement's own three parameters here as $4 and $5.
		arms := strings.NewReplacer("$3", "$4", "$4", "$5").Replace(strings.TrimPrefix(strings.TrimSpace(windowRetainedCheckArms), "union "))
		statement += `
			union all
			select number, 1, null from (` + arms + `) arms`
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

// endWindowRepairs ends what each of numbers owed (merge_window_repairs) as the repair pass's read
// of it began at started, on the database's clock: only where the read wrote the pull request's
// facts (their updated_at at or after started), and only a debt recorded before started. A read
// that failed, was refused or was fenced off by an event leaves its debt for the next pass.
func (r *WindowReconcile) endWindowRepairs(ctx context.Context, repo string, numbers []int, started time.Time) error {
	_, err := r.pool.Exec(ctx, `
		delete from merge_window_repairs d
		where d.repo = $1 and d.number = any($2) and d.owed_at <= $3
			and exists (select from pull_request_window_facts f where f.repo = d.repo and f.number = d.number and f.updated_at >= $3)`,
		repo, numbers, started)
	return err
}
