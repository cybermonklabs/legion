package delivery

// Run starts a bounded repair pass at startup and every WindowReconcileInterval. GitHub's events
// supply the window's facts (window_apply.go). The pass reads the pull requests that owe a repair,
// the merge queue (which also gives the default branch and its head), and the branch rules.
//
// A repository owes a complete read (WindowReconcile.readRepository) if it has never been read
// whole, a stream gap was recorded since its last complete read began, or its base moved. A
// complete read after a base move can leave unknown mergeability, which triggers a bounded number
// of further complete reads at that base (windowColdStartOwed). The merge queue read can also
// discover a base move that the window did not apply and turn that repair into a complete read.
//
// The window records a gap when the stream is recreated, when the delivery durable is recreated
// at the stream's next message with no start of its own, or when the durable stays behind for
// MaxAge minus windowGapAgeMargin (finishWindowEvents). Malformed or undecodable events and a
// drop in pending messages larger than the delivery accounts for can also record a gap. The slow
// reconcile makes a complete read due after an hour of repair periods or an hour on the database
// clock. This covers losses that leave no recorded gap (windowColdStartOwed, windowColdReadPeriods,
// windowColdReadAge).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowRepairReads bounds the pull requests one repair pass reads by name in a repository.
// It reads the longest-owed repair rows first. If more pull requests were due than fit in the
// batch, the repair does not advance read_at.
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

// WindowStream is the notification stream as the repair pass reads it at its start: its identity
// (bus.StreamIDMetadataKey, "" where it carries none), the last sequence it holds and its MaxAge.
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

// natsWindowFeed is the WindowEventFeed of a NATS client: one stream info, one consumer info.
type natsWindowFeed struct{ client *bus.Client }

// NewWindowEventFeed is the WindowEventFeed of client, a connection of Dispatch's NATS user, which
// reads the delivery durable and its stream.
func NewWindowEventFeed(client *bus.Client) WindowEventFeed {
	return natsWindowFeed{client: client}
}

func (f natsWindowFeed) Stream(ctx context.Context) (WindowStream, error) {
	info, err := f.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return WindowStream{}, fmt.Errorf("read the stream: %w", err)
	}
	return WindowStream{ID: info.Config.Metadata[bus.StreamIDMetadataKey], LastSeq: info.State.LastSeq, MaxAge: info.Config.MaxAge}, nil
}

func (f natsWindowFeed) Consumer(ctx context.Context) (WindowConsumer, error) {
	info, err := f.client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable, natsgo.Context(ctx))
	if err != nil {
		return WindowConsumer{}, fmt.Errorf("read the delivery durable: %w", err)
	}
	return WindowConsumer{Bound: info.PushBound, AckFloor: bus.AckFloor(consumerPosition(info)),
		Pending: int(info.NumPending), AckPending: info.NumAckPending}, nil
}

// caughtUpWindowFeed is the WindowEventFeed of a test's window: a stream of one message that the
// delivery durable's bound holder has acknowledged, so each repair pass reads the events applied
// and stamps the repositories it read (CaughtUpWindowEventFeed).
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

// windowEventsThrough is the repair pass's start time on the database's clock and the stream's
// last sequence then. caughtUp compares the delivery durable with that sequence.
type windowEventsThrough struct {
	at  time.Time
	seq uint64
}

// caughtUp reports whether the delivery durable is bound and either its acknowledgement floor
// has reached the pass-start sequence or it has no undelivered or unacknowledged messages.
// The floor can trail the stream's last sequence when the last message is outside the durable's
// filters. Neither test proves that every event's facts were applied or that its repairs ended.
// A missing feed or pass-start reading, or a failed read of the durable, returns false.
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

// windowGapKeep is how long a gap stays recorded: a gap owes the repositories whose last complete
// read began before it a cold start, and every repository reads whole at least hourly.
const windowGapKeep = 7 * 24 * time.Hour

// sweep reads each repository, then repairs stale mergeability with what time is left, within one
// windowPassTimeout, so the first repository of a pass has the whole budget; the repair also runs
// at each refresh. It gives the first turn to the repository whose last first turn was longest
// ago, from a shared record, so a repository started near a deadline still gets a full first turn
// after a lease handoff. An attempt is recorded before its read starts and is not a complete read.
// Where the order cannot be read, the repositories are read in configuration order. The reads
// remain sequential and share one GraphQL pace. A failure does not stop another unless the
// deadline ends; a repository the deadline left unstarted is a failure of the pass, logged as not
// started. Each repository logs its result and failed stage; every call is counted under the
// window caller.
//
// With complete, the pass reads every repository whole. Otherwise it reads the stream at the
// start and chooses a bounded repair or a complete read for each repository (windowColdStartOwed).
// readRepository can also turn a repair into a complete read when the queue shows a base move.
// After the repository reads, finishWindowEvents records whether the durable counts as caught up
// or whether its outage calls for a gap. The pass forgets gaps older than windowGapKeep.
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
		if _, err := r.pool.Exec(ctx, `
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
		if _, err := r.pool.Exec(ctx, `delete from merge_window_event_gaps where recorded_at < clock_timestamp() - $1::interval`, windowGapKeep); err != nil {
			errs = append(errs, fmt.Errorf("forget old gaps: %w", err))
		}
	}
	if ctx.Err() == nil {
		if err := r.readBoundedStaleMergeability(ctx, &cost); err != nil {
			errs = append(errs, err)
		}
	}
	// The pass's one file step, over every repository it read, a complete read or a repair, quiet
	// or not: the files each pull request owes by their own state (passFileHeads), with time of
	// their own past the pass's deadline.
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

// windowUnknownReads bounds the complete reads in a row a repository gets at one base because its
// last one left an open pull request with no mergeable answer, GitHub still computing the merges
// after the base moved there: each costs the repository's list again, one query per 100 open pull
// requests, so three bound one base move at four complete reads in the 15 minutes after it, where
// the answers took longer than one pass to come. The run counts for its base
// (merge_window_repositories.mergeable_unknown_base), so the next base move begins a run of its own.
const windowUnknownReads = 3

// windowColdStartOwed is whether full owes a complete read: no complete read of it is recorded, a
// gap of the window's stream was recorded after its last complete read began, a push event moved
// its base since (base_moved_at), so each mergeable answer it holds is the old base's, its last
// complete read left an open pull request with no mergeable answer and fewer than
// windowUnknownReads in a row have, or the slow reconcile is due, windowColdReadPeriods periods
// (its repair passes, merge_window_repositories.repair_passes) or windowColdReadAge by the
// database's clock after its last complete read began. Each disjunct answers true or false and
// never null: a null would make the whole answer null, which the coalesce for a repository with no
// row reads as a cold start.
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

// startWindowEvents reads, at the repair pass's start, the database's clock and then the stream
// (WindowEventFeed.Stream), which it answers as the events the pass's repairs are stamped through,
// and records a gap where the stream's identity differs from the one the last pass read: the
// stream was created again, and what the old one held is gone. A stream with no identity is
// compared with nothing. The pass goes on without what it could not read.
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
	switch err := r.pool.QueryRow(ctx, `select stream_id from merge_window_event_stream where stream = $1`, bus.Stream).Scan(&stored); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, stream, err
	}
	if stored != nil && *stored != "" && stream.ID != "" && *stored != stream.ID {
		gap := fmt.Sprintf("the stream %s was created again (identity %s, before %s)", bus.Stream, stream.ID, *stored)
		r.logger.Error("dispatch: merge window: events may have been lost before the window applied them; each repository owes a cold start", "gap", gap)
		if err := recordWindowGap(ctx, r.pool, "", gap); err != nil {
			return nil, stream, err
		}
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_event_stream (stream, stream_id) values ($1, $2)
		on conflict (stream) do update set stream_id = excluded.stream_id`, bus.Stream, stream.ID); err != nil {
		return nil, stream, err
	}
	return &windowEventsThrough{at: at, seq: stream.LastSeq}, stream, nil
}

// finishWindowEvents checks the delivery durable after the repository reads. If it counts as
// caught up (caughtUp), it records the pass's start as caught_up_at. If it has not caught up
// since that last recorded time and MaxAge exceeds windowGapAgeMargin, it records a gap when
// the elapsed time reaches MaxAge minus that margin. It then clears caught_up_at, so it records
// another outage only after the durable catches up and falls behind again.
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
	var caughtUpAt *time.Time
	if err := tx.QueryRow(ctx, `select caught_up_at from merge_window_event_stream where stream = $1 for update`, bus.Stream).Scan(&caughtUpAt); err != nil {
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
		where stream = $1`, bus.Stream, caughtUp, through.at, outage); err != nil {
		return caughtUp, err
	}
	return caughtUp, tx.Commit(ctx)
}

// repairPullRequests reads up to windowRepairReads pull requests that owe a repair. It reports
// completion if the selection fit and the reads returned no error. endWindowRepairs can leave a
// repair owed, for example if GitHub still reports unknown mergeability. A rate limit or the end
// of ctx ends the repository's read. The pass reads changed files in a separate step.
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

// windowRepairsDue is the open pull requests of repo that owe the repair pass a read, at most
// windowRepairReads, those an event left owed (merge_window_repairs) first, the longest owed
// first, then each other by number, and whether more were due than it answers:
//
//   - each merge_window_repairs row, including one left by a marker, a merge_conflict, an event at
//     an unrecorded head, a parked event or a missing mergeability answer;
//   - each open head row whose head differs from its facts;
//   - in a repository WithEveryPullRequest names, each open head row with no facts;
//   - each facts row whose state, reviews, stack or approval check is unread;
//   - in check mode, a pull request whose last read found an approval run at another head or with
//     another name, or whose head's checks name an approval run the last read does not match
//     (windowCheckModeSelect).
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

// endWindowRepairs ends what each of numbers owed (merge_window_repairs) as the repair pass's read
// of it began at started, on the database's clock: only a debt recorded before started, and only
// where a read written since started wrote the pull request's facts. writePull alone writes
// mergeable_read_at, with its read's start, in the write an event fences off, so an event that
// reached the row during the read, which writes updated_at and not mergeable_read_at, ends
// nothing. A mergeable debt also needs the read to have answered at the facts' head: an UNKNOWN,
// while GitHub computes, leaves it for the next pass. A read that failed or was refused leaves its
// debt too.
func (r *WindowReconcile) endWindowRepairs(ctx context.Context, repo string, numbers []int, started time.Time) error {
	_, err := r.pool.Exec(ctx, `
		delete from merge_window_repairs d
		where d.repo = $1 and d.number = any($2) and d.owed_at <= $3
			and exists (select from pull_request_window_facts f where f.repo = d.repo and f.number = d.number and f.mergeable_read_at >= $3
				and (d.reason <> $4 or f.mergeable_head = f.head_sha or f.conflicting_head = f.head_sha))`,
		repo, numbers, started, windowRepairMergeable)
	return err
}

// markWindowLostBaseMove writes the uncertain force-push record of repo's default branch that a
// base move with no push event applied owes (readRepository): its push may have been lost, or
// parked past the delivery cap, and its record with it. It writes only while the stored base is
// still prior on that branch, read under the base lock (windowBaseLockKey) and the repository
// row's lock in the transaction of the write: a push event that committed since the pass read
// prior has applied the move itself, with its own record where it was forced, and the repair writes
// nothing over it. It answers whether it wrote.
func markWindowLostBaseMove(ctx context.Context, pool *store.Pool, repo, branch, prior string) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, windowBaseLockKey(repo)); err != nil {
		return false, err
	}
	var still bool
	if err := tx.QueryRow(ctx, `
		select coalesce((select default_branch = $2 and base_sha = $3 from merge_window_repositories where repo = $1 for update), false)`,
		repo, branch, prior).Scan(&still); err != nil || !still {
		return false, err
	}
	if _, err := markWindowBaseForcePush(ctx, tx, windowEnvelope{repo: repo, p: map[string]string{}}, branch); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// markWindowOwedBaseMoves locks the repository's owed branch rows (merge_window_base_moves_owed).
// In the same transaction it writes each uncertain force-push record under the repository's
// base lock (markWindowBaseForcePush) and deletes the owed rows.
func markWindowOwedBaseMoves(ctx context.Context, pool *store.Pool, repo string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, `select base_ref from merge_window_base_moves_owed where repo = $1 order by base_ref for update`, repo)
	if err != nil {
		return err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(refs) == 0 {
		return err
	}
	for _, ref := range refs {
		if _, err := markWindowBaseForcePush(ctx, tx, windowEnvelope{repo: repo, p: map[string]string{}}, ref); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_base_moves_owed where repo = $1 and base_ref = any($2)`, repo, refs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
