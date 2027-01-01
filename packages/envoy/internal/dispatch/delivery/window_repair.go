package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	windowLeftUnproved   = "repair_facts_unproved"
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

// WithEventFeed has the repair pass read the stream at its start and the delivery durable when
// it records a repository. A bounded repair can advance read_at only if the durable counts as
// caught up (caughtUp). With no feed, every pass reads each repository whole.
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

const windowGapKeep = 7 * 24 * time.Hour

// Sweep is one pass over the repositories. A complete one reads each repository whole, and so does
// every pass with no event feed. Any other repairs each repository, and reads whole only one that
// owes its cold start or its slow reconcile (windowColdStartOwed), or whose base has moved. The
// answer says whether every repository was taken up for a whole read; the error names each one
// whose read failed.
//
// It first applies each force push owed, when it starts, to one of its repositories
// (markOwedBaseMoves), which needs no GitHub read, so a read that fails or a deadline that leaves a
// repository unstarted does not keep that repository's push owed. Each attempt waits at most two
// seconds for the repository's base lock and for each owed branch's row, which the intake holds for
// a moment while it owes that branch a newer force push; a row held longer keeps only its own
// branch owed, and a failure is logged and leaves the push owed. Each repository's read tries again
// before its queue read and, where its queue read and base comparison succeed, after them, for a
// push parked while the pass ran. The record of a lost base move found by the base comparison also
// waits at most two seconds for the base lock; where it gives up, that repository's read fails and
// the next pass compares again.
//
// It then reads each repository, then repairs stale mergeability with what time is left, within one
// windowPassTimeout, so the first repository of a pass has the budget that the owed pushes leave;
// the repair also runs at each refresh. Then it reads the changed files of each repository that it
// read or repaired without a failure (readPassFiles), with time of their own past that deadline, so
// no backlog of file lists keeps a later repository from its read and no repository read leaves the
// file reads no time. It gives the first turn to the repository whose last first turn was longest
// ago, from a shared record, so a repository started near a deadline still gets a full first turn
// after a lease handoff; the file reads take the same order. An attempt is recorded before its read
// starts and is not a complete read. Where the order cannot be read, the repositories are read in
// configuration order. The reads remain sequential and their queries use the bulk GraphQL slot. A
// failure does not stop another unless the deadline ends. A repository the deadline left unstarted
// is a failure of the pass, logged as not started, while file reads their end left undone are none.
// Each repository logs its result and failed stage; the pass's line counts the repositories read
// completely (complete_reads); every call is counted under the window caller.
func (r *WindowReconcile) Sweep(ctx context.Context, complete bool) (bool, error) {
	if r == nil || len(r.repos) == 0 {
		return true, nil
	}
	complete = complete || r.events == nil
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(store.WithBackgroundPass(ctx), mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	start := r.clock.Now()
	cost := windowPassCost{lane: githubapp.GraphQLBulk, passEnd: start.Add(windowPassTimeout)}
	r.markOwedBaseMoves(ctx)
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
	errs = append(errs, r.readPassFiles(outer, cost.passEnd, files, &cost)...)
	r.logUnread(&cost)
	r.logger.Info("dispatch: merge window reconcile pass", "repositories", len(r.repos), "repair", !complete, "complete_reads", colds,
		"events_caught_up", caughtUp, "failed", len(errs),
		"queries", cost.queries, "points", cost.points, "open_pages", cost.openPages, "github_time", cost.github, "wait", cost.wait,
		"checks_unread", cost.checksUnread, "queue_entries_unread", cost.queueEntriesUnread,
		"heads_written", cost.headsWritten, "heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "missing_pull_aliases", cost.missingPullAliases,
		"mergeable_asked_again", cost.mergeableAgain, "mergeable_uncomputed", cost.mergeableLeft,
		"files_read", cost.filesRead, "files_capped", cost.filesCapped, "files_failed", cost.filesFailed, "files_left", cost.filesLeft,
		"files_choosing", cost.filesChoosing, "files_longest", cost.filesLongest,
		"wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts())
	return colds == len(repos), errors.Join(errs...)
}

const windowUnknownReads = 3

const windowCompleteReadByAge = mergewindow.GitHubReadBound - WindowReconcileInterval - windowPassTimeout

func (r *WindowReconcile) windowColdStartOwed(ctx context.Context, full string) (bool, error) {
	var cold bool
	err := r.pool.QueryRow(ctx, `
		select coalesce((select w.complete_read_at is null
				or exists (select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo) and g.recorded_at >= w.complete_read_at)
				or coalesce(w.base_moved_at >= w.complete_read_at, false)
				or (w.mergeable_unknown_reads between 1 and $4 and w.mergeable_unknown_base is not distinct from w.base_sha)
				or w.repair_passes + 1 >= $2
				or coalesce(w.complete_read_at <= clock_timestamp() - $3::interval, false)
				or (not w.code_owners_owed and w.read_at <= clock_timestamp() - $5::interval)
			from merge_window_repositories w where w.repo = $1), true)`,
		full, windowColdReadPeriods, windowColdReadAge, windowUnknownReads, windowCompleteReadByAge).Scan(&cold)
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
	due, err := r.windowRepairsDue(ctx, repo, checkMode)
	var left []string
	if len(due) > windowRepairReads {
		left = append(left, windowLeftBound)
		due = due[:windowRepairReads]
	}
	if err != nil || len(due) == 0 {
		return left, err
	}
	repairs, err := r.loadWindowRepairs(ctx, repo.full, due)
	if err != nil {
		return left, err
	}
	readErr := r.readDirectWithRepairs(ctx, repo, due, cost, repairs)
	if err := r.endWindowRepairs(ctx, repo.full, repairs, checkMode); err != nil {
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

func (r *WindowReconcile) windowRepairsDue(ctx context.Context, repo windowRepo, checkMode bool) ([]int, error) {
	statement, args := r.windowRepairCandidates(repo, checkMode, false)
	statement += `
		select number from due
		group by number
		order by min(rank), min(owed_at) nulls last, number
		limit $` + fmt.Sprint(len(args)+1)
	rows, err := r.pool.Query(ctx, statement, append(args, windowRepairReads+1)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func (r *WindowReconcile) windowRepairsOutstanding(ctx context.Context, repo windowRepo, checkMode bool) (bool, error) {
	statement, args := r.windowRepairCandidates(repo, checkMode, true)
	var outstanding bool
	err := r.pool.QueryRow(ctx, statement+`select exists (select from due)`, args...).Scan(&outstanding)
	return outstanding, err
}

func (r *WindowReconcile) windowRepairCandidates(repo windowRepo, checkMode, coverage bool) (string, []any) {
	statement := `
		with candidates as (
			select number, 0 as rank, owed_at from merge_window_repairs where repo = $1
			union all
			select h.number, 1, null from pull_request_heads h join pull_request_window_facts f on f.repo = $1 and f.number = h.number
				where lower(h.repo) = lower($1) and h.state = 'open'
					and (f.head_sha <> h.head_sha or (f.stack_base <> '' and f.stack_base <> h.base_ref))
			union all
			select h.number, 1, null from pull_request_heads h
				where $2 and lower(h.repo) = lower($1) and h.state = 'open'
					and not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = h.number)
			union all
			select number, 1, null from pull_request_window_facts where repo = $1 and unread && $3::text[]`
	args := []any{repo.full, slices.Contains(r.every, repo.full),
		windowNames(mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack)}
	if checkMode {
		statement += `
			union all
			select number, 1, null from (` + windowCheckModeSelect("$4", "$5", coverage) + `) arms`
		args = append(args, mergewindow.UnreadApprovalCheck, r.approvalCheck.Name)
	}
	statement += `
		), due as (
			select * from candidates
			where not exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = candidates.number and h.state <> 'open')
		)
		`
	return statement, args
}

type windowRepairDebt struct {
	owedAt                     time.Time
	reason, head, base         string
	mergeabilityOnlyAtHeldHead bool
}

func (d windowRepairDebt) canReuseMergeability(p windowGitHubPull) bool {
	return d.mergeabilityOnlyAtHeldHead && p.State == "OPEN" && p.Head != "" && p.BaseRef != "" &&
		d.head == p.Head && d.base == p.BaseRef && (p.Mergeable == "MERGEABLE" || p.Mergeable == "CONFLICTING")
}

type windowRepairAnswer struct {
	Number int       `json:"number"`
	OwedAt time.Time `json:"owed_at"`
	ReadAt time.Time `json:"read_at"`
	Head   string    `json:"head"`
	Base   string    `json:"base"`
	Answer string    `json:"answer"`
	State  string    `json:"state"`
}

type windowRepairBatch struct {
	owed    map[int]windowRepairDebt
	answers []windowRepairAnswer
}

func (r *WindowReconcile) loadWindowRepairs(ctx context.Context, repo string, direct []int) (*windowRepairBatch, error) {
	batch := &windowRepairBatch{owed: make(map[int]windowRepairDebt)}
	rows, err := r.pool.Query(ctx, `
		select d.number, d.owed_at, d.reason, coalesce(f.head_sha, ''), coalesce(f.stack_base, ''),
			coalesce(d.reason = $3 and d.mergeability_owed_at = d.owed_at and exists (
				select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number
					and h.state = 'open' and h.head_sha = f.head_sha and h.base_ref = f.stack_base), false)
		from merge_window_repairs d
		left join pull_request_window_facts f on f.repo = d.repo and f.number = d.number
		where d.repo = $1 and ($2::integer[] is null or d.number = any($2))`,
		repo, direct, windowRepairMergeable)
	if err != nil {
		return nil, err
	}
	var number int
	var debt windowRepairDebt
	_, err = pgx.ForEachRow(rows, []any{&number, &debt.owedAt, &debt.reason, &debt.head, &debt.base, &debt.mergeabilityOnlyAtHeldHead}, func() error {
		batch.owed[number] = debt
		return nil
	})
	return batch, err
}

func (b *windowRepairBatch) record(repo windowRepo, p windowGitHubPull, started time.Time) {
	if b == nil || p.Head == "" || p.BaseRef == "" || !strings.EqualFold(repo.full, repo.gitHubName()) {
		return
	}
	debt, owed := b.owed[p.Number]
	if !owed {
		return
	}
	switch debt.reason {
	case windowRepairMergeable:
		if p.State != "OPEN" || (p.Mergeable != "MERGEABLE" && p.Mergeable != "CONFLICTING") {
			return
		}
	default:
		if p.State != "OPEN" && p.State != "CLOSED" && p.State != "MERGED" {
			return
		}
	}
	b.answers = append(b.answers, windowRepairAnswer{p.Number, debt.owedAt, started, p.Head, p.BaseRef, p.Mergeable, p.State})
}

func (r *WindowReconcile) endWindowRepairs(ctx context.Context, repo string, batch *windowRepairBatch, checkMode bool) error {
	if len(batch.answers) == 0 {
		return nil
	}
	unread := windowNames(mergewindow.UnreadReviews, mergewindow.UnreadStack)
	if checkMode {
		unread = append(unread, mergewindow.UnreadApprovalCheck)
	}
	_, err := duty.ExecFenced(ctx, r.pool, `
		delete from merge_window_repairs d using jsonb_to_recordset($2::jsonb) as read(
			number integer, owed_at timestamptz, read_at timestamptz, head text, base text, answer text, state text)
		where d.repo = $1 and d.number = read.number and d.owed_at = read.owed_at
			and exists (select from pull_request_window_facts f where f.repo = d.repo and f.number = d.number
				and f.mergeable_read_at = read.read_at and f.head_sha = read.head
				and case when read.state = 'OPEN' then
					f.closed_head is distinct from read.head
					and f.stack_base = read.base
					and not exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number
						and (h.state <> 'open' or h.head_sha <> read.head or h.base_ref <> read.base))
					and not exists (select from merge_window_repositories w where w.repo = d.repo
						and w.default_branch = read.base and w.base_moved_at >= read.read_at)
					and not exists (select from merge_window_base_force_pushes b where b.repo = d.repo
						and b.base_ref = read.base and b.invalidated_at >= read.read_at)
					else f.closed_head = read.head
						and not exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number
							and h.state = 'open')
					end
				and (d.reason <> $3
					or (exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number
							and h.state = 'open' and h.head_sha = read.head and h.base_ref = read.base)
						and ((read.answer = 'MERGEABLE' and f.mergeable_head = read.head and f.mergeable_base_ref = read.base)
							or (read.answer = 'CONFLICTING' and f.conflicting_head = read.head and f.conflicting_base_ref = read.base))))
				and ((d.reason = $3 and d.mergeability_owed_at = d.owed_at)
					or (not (f.unread && $4::text[]) and (read.state <> 'OPEN' or f.stack_head = read.head))))`,
		repo, batch.answers, windowRepairMergeable, unread)
	return err
}

func markWindowLostBaseMove(ctx context.Context, pool *store.Pool, repo, branch, prior string, priorMovedAt *time.Time) (bool, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := limitWindowLockWaits(ctx, tx); err != nil {
		return false, err
	}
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
	if err := limitWindowLockWaits(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select base_ref from merge_window_base_moves_owed where repo = $1 order by base_ref`, repo)
	if err != nil {
		return err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(refs) == 0 {
		return err
	}
	if err := lockWindowBase(ctx, tx, repo); err != nil {
		return err
	}
	var failed []error
	for _, ref := range refs {
		if err := markWindowOwedBaseMove(ctx, tx, repo, ref); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", ref, err))
		}
	}
	return errors.Join(append(failed, tx.Commit(ctx))...)
}

func limitWindowLockWaits(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `set local lock_timeout = '2s'`)
	return err
}

func markWindowOwedBaseMove(ctx context.Context, tx pgx.Tx, repo, ref string) error {
	branch, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, branch)
	var uncertain, rewritten bool
	var uncertainAt, rewrittenAt *time.Time
	err = branch.QueryRow(ctx, `
		select uncertain or coalesce(pushed_owed_at = owed_at and uncertain_pushed_at is not null, false), not uncertain,
			case when pushed_owed_at = owed_at then nullif(uncertain_pushed_at, '-infinity') end,
			case when pushed_owed_at = owed_at then nullif(rewrite_pushed_at, '-infinity') end
		from merge_window_base_moves_owed where repo = $1 and base_ref = $2 for update`, repo, ref).Scan(&uncertain, &rewritten, &uncertainAt, &rewrittenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if uncertain {
		if _, err := markWindowBaseForcePush(ctx, branch, repo, ref, uncertainAt, true, false); err != nil {
			return err
		}
	}
	if rewritten {
		older := uncertain && uncertainAt == nil && rewrittenAt != nil
		if _, err := markWindowBaseForcePush(ctx, branch, repo, ref, rewrittenAt, false, older); err != nil {
			return err
		}
	}
	if _, err := branch.Exec(ctx, `delete from merge_window_base_moves_owed where repo = $1 and base_ref = $2`, repo, ref); err != nil {
		return err
	}
	return branch.Commit(ctx)
}

func (r *WindowReconcile) markOwedBaseMoves(ctx context.Context) {
	rows, err := r.pool.Query(ctx, `select distinct repo from merge_window_base_moves_owed where repo = any($1) order by repo`, r.repos)
	var repos []string
	if err == nil {
		repos, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: owed base moves not read before the GitHub reads; they stay owed, and a later attempt applies them",
			"error", err)
		return
	}
	for _, full := range repos {
		if err := markWindowOwedBaseMoves(ctx, r.pool, full); err != nil {
			r.logger.Warn("dispatch: merge window: owed base moves not applied before the GitHub reads; they stay owed, and a later attempt applies them",
				"repo", full, "error", err)
		}
	}
}
