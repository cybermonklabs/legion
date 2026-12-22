package mergewindow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// passRetry is the schedule of a repository's wait after a pass that did not complete, or after a
// failed check-token mint, its installation lookup included, that GitHub named no wait for, read
// by the failures before it (passRetryAfter): 5 s after the first, doubling to a minute.
var passRetry = retry.Backoff{Base: 5 * time.Second, Cap: time.Minute}

// passRetryAfter is passRetry's wait with failures failures before it.
func passRetryAfter(failures int) time.Duration {
	return passRetry.Ceiling(failures + 1)
}

// passState is a repository's row of merge_window_passes as a pass reads it. watched is its
// watched_at, or the pass's now where the repository has no row yet: whichever pass write first
// inserts the row stores that time, and no later write moves it.
type passState struct {
	completed, pending string
	retryAt            time.Time
	mintRetryAt        time.Time
	mintGiveWaySince   time.Time
	failures           int
	observe            bool
	watched            time.Time
	// decided is the completed-input fingerprint whose decisions merge_window_decisions holds,
	// "" for none.
	decided string
}

func (e *Evaluator) readPass(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string, now time.Time) (passState, error) {
	var s passState
	var retry, mintRetry, mintGiveWay *time.Time
	// watched_at is when the window began reading repo. For a repository never read whole the
	// window counts GitHubReadBound from this stored time, so every replica posts one verdict.
	err := lease.QueryRow(ctx, `select completed, pending, retry_at, failures, watched_at,
		mint_retry_at, mint_give_way_since,
		exists (select 1 from merge_window_post_attempts a where a.repo=$1 and a.head_sha=any($2::text[])
			and a.unresolved and (a.observe_after is null or a.observe_after<=$3)),
		coalesce((select input from merge_window_decision_inputs where repo=$1), '')
		from merge_window_passes where repo=$1`, repo, heads, now).Scan(&s.completed, &s.pending, &retry, &s.failures, &s.watched,
		&mintRetry, &mintGiveWay, &s.observe, &s.decided)
	if errors.Is(err, pgx.ErrNoRows) {
		return passState{watched: now}, nil
	}
	if retry != nil {
		s.retryAt = *retry
	}
	if mintRetry != nil {
		s.mintRetryAt = *mintRetry
	}
	if mintGiveWay != nil {
		s.mintGiveWaySince = *mintGiveWay
	}
	return s, err
}

// bulkLeaseWriteBound bounds a lease write whose size the backlog sets rather than a key: the
// journal of Dispatch's recorded changes, which after an outage holds up to dispatchChangeLife of
// them, and a decision of up to journalReadLimit rows. duty.LeaseCallFrom's bound is sized for rows
// written by their key; a bulk write that outlasts it has its statement cut and the lease's session
// closed, so the next pass meets the same backlog.
const bulkLeaseWriteBound = 2 * time.Minute

// inLeaseTx runs key-sized writes on the session that holds the advisory lock, bounded by
// duty.LeaseCallFrom. Once started, the writes still belong to this pass even during shutdown.
// Detach from the pass's cancellation because pgx closes the session if begin or commit meets a
// cancelled context.
func inLeaseTx(ctx context.Context, lease *pgxpool.Conn, fn func(context.Context, pgx.Tx) error) error {
	return leaseTx(ctx, lease, duty.LeaseCallFrom, fn)
}

// inBulkLeaseTx is inLeaseTx for a bulk write, bounded by bulkLeaseWriteBound.
func inBulkLeaseTx(ctx context.Context, lease *pgxpool.Conn, fn func(context.Context, pgx.Tx) error) error {
	return leaseTx(ctx, lease, func(ctx context.Context) (context.Context, context.CancelFunc) {
		return clock.Real().WithTimeout(context.WithoutCancel(ctx), bulkLeaseWriteBound)
	}, fn)
}

func leaseTx(ctx context.Context, lease *pgxpool.Conn, call func(context.Context) (context.Context, context.CancelFunc), fn func(context.Context, pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := call(ctx)
	defer cancel()
	tx, err := store.BeginOn(ctx, lease, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func execLeaseWrite(ctx context.Context, lease *pgxpool.Conn, sql string, args ...any) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

func execBulkLeaseWrite(ctx context.Context, lease *pgxpool.Conn, sql string, args ...any) error {
	return inBulkLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// recordMintRetry changes only the fresh mint's cooldown, never the publication retry.
// A cached token's publication does not call it.
func (e *Evaluator) recordMintRetry(lease *pgxpool.Conn, m *member, retry *time.Time) {
	err := execLeaseWrite(m.ctx, lease, `insert into merge_window_passes (repo, watched_at, mint_retry_at)
		values ($1,$2,$3) on conflict (repo) do update set mint_retry_at=excluded.mint_retry_at`,
		m.repo, m.state.watched, retry)
	if err != nil {
		m.log.Error("dispatch: merge window: record the check-token mint retry", "error", err)
	}
}

// beginGiveWayMint spends the unread gap's one fresh mint before HTTP, under the pass's lease.
// It stores the gap's original start, which keeps PostgreSQL's timestamp precision across replicas.
func (e *Evaluator) beginGiveWayMint(lease *pgxpool.Conn, m *member) error {
	if m.mintGiveWaySince.IsZero() {
		return nil
	}
	err := execLeaseWrite(m.ctx, lease, `insert into merge_window_passes (repo, watched_at, mint_give_way_since)
		values ($1,$2,$3) on conflict (repo) do update set mint_give_way_since=excluded.mint_give_way_since`,
		m.repo, m.state.watched, m.mintGiveWaySince)
	if err != nil {
		return fmt.Errorf("record the give-way mint attempt: %w", err)
	}
	return nil
}

func (e *Evaluator) finishPass(lease *pgxpool.Conn, repo, fingerprint string, complete bool, due time.Time, failures int, lending []deliveryrank.StackLending) time.Time {
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	if complete {
		e.mu.Lock()
		told := e.lendingTold[repo]
		e.mu.Unlock()
		broker := e.broker()
		var changed []model.Event
		err := inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
			appended, err := storeStackLending(ctx, tx, broker, repo, lending, e.clock().Now().UTC(), told)
			if err != nil {
				return err
			}
			changed = appended
			_, err = tx.Exec(ctx, `update merge_window_passes set completed=$2, pending='', retry_at=null, failures=0 where repo=$1`, repo, fingerprint)
			return err
		})
		if err == nil {
			for _, event := range changed {
				broker.Publish(event)
			}
			e.mu.Lock()
			if e.lendingTold == nil {
				e.lendingTold = map[string]bool{}
			}
			e.lendingTold[repo] = true
			e.mu.Unlock()
			return time.Time{}
		}
		e.log().Error("dispatch: merge window: record the completed input", "repository", repo, "error", err)
	}
	if due.IsZero() {
		due = e.clock().Now().Add(passRetryAfter(failures))
	}
	err := execLeaseWrite(ctx, lease, `update merge_window_passes set retry_at=$2, failures=least(failures+1,8) where repo=$1`, repo, due)
	if err != nil {
		e.log().Error("dispatch: merge window: record the retry", "repository", repo, "error", err)
	}
	return due
}

// broker is Events, or the evaluator's own broker where Events is nil.
func (e *Evaluator) broker() *events.Broker {
	if e.Events != nil {
		return e.Events
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ownEvents == nil {
		e.ownEvents = events.NewBroker()
	}
	return e.ownEvents
}

// StackLendingChangedEventType is the event a completed pass appends where it changes a
// repository's stack lending, in the transaction that stores it, on each project that names the
// repository (events.RepositoryProjects): the whole lending the pass leaves, so a reader holds
// each lending from the pass that made it to the pass that ended it. A process's first completed
// pass of a repository appends it whether or not the lending changed, so a reader learns the
// lending that stood before the process started. It names the pull requests by number alone, and
// no issue, which a reader of one of those projects may not see. It is quiet (events.Quiet).
const StackLendingChangedEventType = "merge_window.stack_lending_changed"

// StackLendingChangedPayload is a merge_window.stack_lending_changed's payload: the repository, the
// pass's number and completion time, and each lending the pass leaves, in (lower, lender) order.
// Pass is taken from merge_window_judgements, in the transaction that completes the pass, under the
// merge window's lease, so the repository's passes are in the order of their numbers whatever the
// replicas' clocks say, and no two share one.
type StackLendingChangedPayload struct {
	Repo    string             `json:"repo"`
	Pass    int64              `json:"pass"`
	PassAt  time.Time          `json:"pass_at"`
	Lending []StackLendingEdge `json:"lending"`
}

// StackLendingEdge is one lending: the ready upper layer Lender lends its rank to the open lower
// layer Lower, which it waits for, in the GitHub stack Stack whose trunk is Trunk.
type StackLendingEdge struct {
	Lower  int    `json:"lower"`
	Lender int    `json:"lender"`
	Stack  int    `json:"stack"`
	Trunk  string `json:"trunk"`
}

// storeStackLending replaces repo's lending inside the transaction that completes its pass.
// A completed pass that lends nothing clears the rows; a failed or incomplete pass keeps the
// last completed pass's rows. passAt is the completion time, supplied only by finishPass. Where
// the lending it stores differs from the rows it replaces, or told is false (this process has not
// appended the repository's lending yet), it appends merge_window.stack_lending_changed through
// broker and answers the events, which the caller publishes once tx commits.
func storeStackLending(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, lending []deliveryrank.StackLending, passAt time.Time, told bool) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `select lower_pr, lender_pr, stack_number, stack_trunk from merge_window_stack_lending
		where repo = $1 order by lower_pr, lender_pr`, repo)
	if err != nil {
		return nil, err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StackLendingEdge])
	if err != nil {
		return nil, err
	}
	edges := make([]StackLendingEdge, len(lending))
	batch := &pgx.Batch{}
	batch.Queue(`delete from merge_window_stack_lending where repo = $1`, repo)
	for i, l := range lending {
		batch.Queue(`insert into merge_window_stack_lending
			(repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
			values ($1,$2,$3,$4,$5,$6,$7,$8)`,
			repo, l.PullRequest.Number, l.Issue, l.LenderPullRequest.Number, l.Lender, l.Stack.Number, l.Stack.Trunk, passAt)
		edges[i] = StackLendingEdge{Lower: l.PullRequest.Number, Lender: l.LenderPullRequest.Number, Stack: l.Stack.Number, Trunk: l.Stack.Trunk}
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	slices.SortFunc(edges, func(a, b StackLendingEdge) int {
		if a.Lower != b.Lower {
			return a.Lower - b.Lower
		}
		return a.Lender - b.Lender
	})
	if told && slices.Equal(stored, edges) {
		return nil, nil
	}
	projects, err := events.RepositoryProjects(ctx, tx, repo)
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	var pass int64
	if err := tx.QueryRow(ctx, `select nextval('merge_window_judgements')`).Scan(&pass); err != nil {
		return nil, err
	}
	return broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: StackLendingChangedEventType,
		Actor: model.Actor{Kind: "system", ID: "merge-window"}, Payload: StackLendingChangedPayload{Repo: repo, Pass: pass, PassAt: passAt, Lending: edges}})
}

// reservePost serializes a rolling budget on the installation, not on a token, repository or
// process: it reserves an attempt while the installation's attempts of the last minute are fewer
// than perMinute and those of the last hour fewer than perHour, PostsPerMinute and PostsPerHour for
// every post but a patch of a cap wait's numbers, which gets half of each (CapWaitPostsPerMinute,
// CapWaitPostsPerHour). Its transaction ends before HTTP. Ambiguous transport failures keep the
// reservation.
func (e *Evaluator) reservePost(ctx context.Context, installation string, now time.Time, perMinute, perHour int) (int64, time.Time, error) {
	return reserveCheckWrite(ctx, e.Pool, installation, &now, perMinute, perHour)
}

type repositoryToken struct {
	value   string
	expires time.Time
}

// cachedRepoToken peeks at a repository's live token without minting one.
func (e *Evaluator) cachedRepoToken(repo string, cache *map[string]repositoryToken) string {
	e.mu.Lock()
	cached := (*cache)[repo]
	e.mu.Unlock()
	if e.clock().Now().Before(cached.expires.Add(-time.Minute)) {
		return cached.value
	}
	return ""
}

func (e *Evaluator) repoToken(ctx context.Context, owner, name, repo string, cache *map[string]repositoryToken, mint func(context.Context, string, string) (string, time.Time, error)) (string, error) {
	if cached := e.cachedRepoToken(repo, cache); cached != "" {
		return cached, nil
	}
	value, expires, err := mint(ctx, owner, name)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	if *cache == nil {
		*cache = make(map[string]repositoryToken)
	}
	(*cache)[repo] = repositoryToken{value, expires}
	e.mu.Unlock()
	return value, nil
}

// A memo holds one repository's worker answers at one base, the default branch's head, at which
// one worker build's answer never changes. The memo names no worker build, so an answer an older
// worker gave stands until that head moves. answers keeps only the conflict answers the last pass
// that asked the worker needed (ask). Successful answers survive unrelated wakes; errors other
// than the deterministic stale-stack result are retried with pass backoff.
type workerMemo struct {
	base          string
	answers       Answers
	approvalCarry map[conflicts.ForwardMergePair]rankEligibility
}

func (e *Evaluator) memo(repo, base string) *workerMemo {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.work == nil {
		e.work = map[string]*workerMemo{}
	}
	m := e.work[repo]
	if m == nil || m.base != base {
		m = &workerMemo{base: base, answers: Answers{}}
		e.work[repo] = m
	}
	return m
}

func staleStack(a conflicts.Answer) bool {
	return a.Verdict == conflicts.VerdictError && strings.HasPrefix(a.Error, conflicts.StackNotUpToDatePrefix)
}

// publicationLease exposes only the connection already acquired by duty.Exclusive. Its callback
// and the woken runner use it sequentially; no second lease, goroutine or transaction spans HTTP.
type publicationLease struct {
	duty.Leases
	conn *pgxpool.Conn
}

func (l *publicationLease) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := l.Leases.Acquire(ctx)
	l.conn = conn
	return conn, err
}

// beginPublication journals attempt's write at head before it is sent. A hold that is not zero
// becomes the attempt's success_held_until and its next read, so they hold even if the pass that
// sends the write ends before its answer.
func beginPublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo, head string, create bool, hold time.Time) error {
	var held *time.Time
	if !hold.IsZero() {
		held = &hold
	}
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update merge_window_post_attempts set repo=$2, head_sha=$3, unresolved=true, creates_run=$4,
		success_held_until=$5, observe_after=$5 where id=$1`, attempt, repo, head, create, held); err != nil {
			return err
		}
		if create {
			if _, err := tx.Exec(ctx, `update merge_window_verdicts set confirmed=false where repo=$1 and head_sha=$2`, repo, head); err != nil {
				return err
			}
		}
		return nil
	})
}

func refusePublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo, head string, create, confirmed bool) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update merge_window_post_attempts set unresolved=false where id=$1`, attempt); err != nil {
			return err
		}
		if create {
			if _, err := tx.Exec(ctx, `update merge_window_verdicts set confirmed=$3 where repo=$1 and head_sha=$2`, repo, head, confirmed); err != nil {
				return err
			}
		}
		return nil
	})
}

func confirmPublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo string, v HeadVerdict, id int64, summary string, at time.Time, confirmed bool) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
		insert into merge_window_verdicts (repo,head_sha,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed)
		values ($1,$2,$3,$4,$5,$6,$7,$8)
		on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
			title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed`,
			repo, v.Head, id, v.Conclusion, v.Title, summary, at, confirmed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update merge_window_post_attempts set unresolved=false where id=$1`, attempt); err != nil {
			return err
		}
		return nil
	})
}

// A result from a lost session can record its own receipt and request observation, but cannot
// overwrite a successor's verdict or completed input. A crash or a lost receipt leaves the
// intent unresolved and observed instead, until a read of its head settles it.
func (e *Evaluator) publicationReceipt(attempt, id int64) {
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_, err := e.Pool.Exec(ctx, `with receipt as (
		update merge_window_post_attempts set received_run_id=$2, observe_after=null
		where id=$1 and unresolved returning repo,head_sha)
		select pg_notify($3, repo || '/' || head_sha) from receipt`, attempt, id, MergeWindowChannel)
	if err != nil {
		e.log().Error("dispatch: merge window: record an unconfirmed write's receipt", "attempt", attempt, "error", err)
	}
}

// publicationReadsPerPass bounds observation requests and the due heads selected per repository.
const publicationReadsPerPass = 60

// The request budget is shared across every head and repository of this leased pass. Each
// latest/history page and the App lookup consumes one slot, including refused requests.
type publicationReadBudget struct {
	remaining int
	appID     int64
}

func (b *publicationReadBudget) take() error {
	if b.remaining == 0 {
		return errors.New("the pass's publication-read budget is exhausted")
	}
	b.remaining--
	return nil
}

// Only unresolved writes cost a read. Oldest observations go first. Both the shared request
// budget and the repository's remaining worker/read deadline bound paging and decoding work.
// Non-subject intents sleep at infinity; exact subject reentry makes them due before reading.
// No receipt is forgotten merely because a draft, dismissed approval or closure hid its head.
// A head is held, and stays unread for the pass, while an unresolved create with no receipt has a
// success_held_until ahead: post sets it before it sends a create of a success and moves it after
// a lost answer, and the head's absence keeps it, so a head that comes back has its next read when
// the hold ends.
func (e *Evaluator) observePublications(ctx context.Context, lease *pgxpool.Conn, repo, owner, name, token string, heads []string, posted map[string]verdictRow, now time.Time, reads *publicationReadBudget) (map[string]bool, bool) {
	if err := execLeaseWrite(ctx, lease, `update merge_window_post_attempts set
		observe_after=case when not(head_sha=any($2::text[])) then 'infinity'::timestamptz
			when received_run_id=0 and success_held_until>$3 then success_held_until
			else null::timestamptz end
		where repo=$1 and unresolved and (
			(head_sha=any($2::text[]) and observe_after='infinity'::timestamptz)
			or (not(head_sha=any($2::text[])) and observe_after is distinct from 'infinity'::timestamptz))`,
		repo, heads, now); err != nil {
		e.log().Error("dispatch: merge window: defer inactive publication intents", "error", err)
		return allUnread(heads), false
	}
	// settled holds each attempt reserved postSettled ago or more, but for a create with a receipt,
	// which the read of its run settles; received holds the runs those receipts name; held is
	// whether a hold lasts at the head.
	type observation struct {
		head          string
		receipts      []int64
		received      []int64
		knownReceipts []int64
		unanswered    []int64
		settled       []int64
		held          bool
	}
	rows, err := lease.Query(ctx, `select a.head_sha,
		coalesce(array_agg(a.id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.received_run_id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id>0),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id=0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.attempted_at<=$5 and not(a.creates_run and a.received_run_id>0)),'{}'::bigint[]),
		exists (select 1 from merge_window_post_attempts h where h.repo=$1 and h.head_sha=a.head_sha and h.unresolved
			and h.received_run_id=0 and h.success_held_until>$3)
		from merge_window_post_attempts a
		where a.repo=$1 and a.head_sha=any($2::text[]) and a.unresolved and (a.observe_after is null or a.observe_after<=$3)
		group by a.head_sha order by min(coalesce(a.observe_after,'-infinity'::timestamptz)),a.head_sha limit $4`,
		repo, heads, now, publicationReadsPerPass, now.Add(-postSettled))
	if err != nil {
		e.log().Error("dispatch: merge window: read unresolved publications", "error", err)
		return allUnread(heads), false
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observation, error) {
		var o observation
		err := row.Scan(&o.head, &o.receipts, &o.received, &o.knownReceipts, &o.unanswered, &o.settled, &o.held)
		return o, err
	})
	if err != nil {
		e.log().Error("dispatch: merge window: collect unresolved publications", "error", err)
		return allUnread(heads), false
	}
	// Backoff is not a successful observation. Keep every unresolved subject unread
	// until this pass actually observes it; otherwise another input wake could mint
	// success merely because a failed observation's retry time is still in the future.
	unread := map[string]bool{}
	more, err := lease.Query(ctx, `select distinct head_sha from merge_window_post_attempts
		where repo=$1 and head_sha=any($2::text[]) and unresolved`, repo, heads)
	if err == nil {
		var head string
		_, err = pgx.ForEachRow(more, []any{&head}, func() error {
			unread[head] = true
			return nil
		})
	}
	if err != nil {
		e.log().Error("dispatch: merge window: identify unread publication intents", "error", err)
		return allUnread(heads), false
	}
	if len(pending) == 0 {
		return unread, len(unread) == 0
	}
	readCtx, cancel := e.clock().WithTimeout(ctx, max(0, now.Add(askTimeout).Sub(e.clock().Now())))
	defer cancel()
	appBefore := reads.remaining
	appID, appErr := reads.appID, error(nil)
	if appID == 0 {
		appErr = reads.take()
		if appErr == nil {
			appID, _, appErr = e.GitHub.AppIdentity(readCtx)
			if appErr == nil {
				reads.appID = appID
			}
		}
	}
	appAttempted := reads.remaining < appBefore
	all := true
	for _, o := range pending {
		head := o.head
		var observation publicationObservation
		readErr := appErr
		before := reads.remaining
		if readErr == nil {
			observation, readErr = e.latestPublication(readCtx, owner, name, token, head, appID, reads)
		}
		if readErr != nil {
			unread[head], all = true, false
			e.log().Error("dispatch: merge window: observe an unresolved publication", "head", head, "error", readErr)
			if reads.remaining < before || (appErr != nil && appAttempted) {
				// Failed reads have their own durable delay, independent of input
				// fingerprints. Do not delay unattempted heads on budget exhaustion,
				// or overwrite the wake from a receipt that arrived during this read.
				if err := execLeaseWrite(ctx, lease, `update merge_window_post_attempts set observe_after=$3
					where repo=$1 and head_sha=$2 and unresolved
						and (received_run_id=0 or id=any($4::bigint[]))
						and (observe_after is null or observe_after<=$5)`,
					repo, head, e.clock().Now().Add(PassInterval), o.knownReceipts, now); err != nil {
					e.log().Error("dispatch: merge window: defer a failed publication observation", "head", head, "error", err)
				}
			}
			continue
		}
		found, err := e.recoverLostCreates(ctx, lease, repo, head, o.unanswered, o.received, o.held, observation, posted, now)
		if err != nil {
			e.log().Error("dispatch: merge window: record the runs of lost creates", "head", head, "error", err)
			unread[head], all = true, false
			continue
		}
		o.receipts = append(o.receipts, found...)
		latest := observation.latest
		row, exists := posted[head]
		if exists {
			if latest.id != row.id || latest.conclusion != row.conclusion || observation.highestID > row.id {
				row.confirmed = false
			} else if latest.title != row.title || latest.summary != row.summary {
				// An ambiguous PATCH never loses its run identity: it may have set the run's
				// title and summary or not, and the next pass patches both again.
				row.summary = ""
			}
			if err := execLeaseWrite(ctx, lease, `update merge_window_verdicts set confirmed=$3,summary_sha256=$4 where repo=$1 and head_sha=$2`,
				repo, head, row.confirmed, row.summary); err != nil {
				e.log().Error("dispatch: merge window: invalidate an observed publication", "head", head, "error", err)
				unread[head], all = true, false
				continue
			}
			posted[head] = row
		}
		// Retire a create whose receipt names a run this read lists, and every settled attempt: the
		// client sent nothing of its write after postSendBy and GitHub ends its work on a request
		// within ten seconds, so the read is taken as GitHub's answer to it, a create's run found
		// above by its external_id or none. IDs detect uncertainty; they do not stand in for GitHub's
		// completion/admission ordering. Until it settles, a PATCH, which has no new id to order its
		// output, and a create GitHub may still take stay observable. A create that holds the head is
		// read again when its hold ends, so the head's success waits for its hold alone.
		if err := execLeaseWrite(ctx, lease, `update merge_window_post_attempts set
			unresolved=not((id=any($4::bigint[]) and received_run_id=any($5::bigint[])) or id=any($6::bigint[])),
			observe_after=case when creates_run and received_run_id>0 and not(id=any($4::bigint[])) then null
				when received_run_id=0 and success_held_until>$7 then success_held_until else $3::timestamptz end
			where repo=$1 and head_sha=$2 and unresolved`, repo, head, now.Add(PassInterval), o.receipts, observation.ids, o.settled, now); err != nil {
			e.log().Error("dispatch: merge window: schedule publication observation", "head", head, "error", err)
			unread[head], all = true, false
		} else {
			if !o.held {
				delete(unread, head)
			}
			for _, attempt := range o.unanswered {
				if slices.Contains(o.settled, attempt) && !slices.Contains(found, attempt) {
					// A create an older build sent carries the head alone as its external_id, so no
					// read can find it by its attempt; the line says so rather than claim no run.
					e.log().Info("dispatch: merge window: a lost create made no run, unless an older build sent it",
						"repository", repo, "head", head, "attempt", attempt)
				}
			}
		}
	}
	return unread, all && len(unread) == 0
}

// createExternalID is the external_id a create of head sends: the head and the attempt that
// journals the create (merge_window_post_attempts.id), joined by a colon. GitHub's check-run API
// takes no idempotency key, so a create whose answer was lost is found again by this id
// (recoverLostCreates).
func createExternalID(head string, attempt int64) string {
	return head + ":" + strconv.FormatInt(attempt, 10)
}

// recoverLostCreates finds the run of each create of head whose answer was lost (unanswered: its
// attempt holds no receipt) by the external_id that create sent (createExternalID), and records it
// as that attempt's receipt, as the create's answer would have. Where that run is GitHub's latest
// at the head, it becomes the head's posted run in the same transaction, posted at now, and once
// that commits posted holds the row it wrote, so the plan patches the run the lost create made
// rather than create a second one. A run a receipt names (received), which a session that lost its
// lease records in place of the head's posted run, becomes the posted run the same way where it is
// GitHub's latest and no run of the App has a higher id. While a create of a success holds the head
// (held), an adopted run is written unconfirmed, since that create can still land above it. It logs
// each run it found, since no answer logged it (post), and answers the attempts it recorded a
// receipt for.
func (e *Evaluator) recoverLostCreates(ctx context.Context, lease *pgxpool.Conn, repo, head string, unanswered, received []int64, held bool,
	observed publicationObservation, posted map[string]verdictRow, now time.Time) ([]int64, error) {
	var found []int64
	adopt := slices.Contains(received, observed.latest.id) && observed.highestID <= observed.latest.id &&
		posted[head].id != observed.latest.id
	for _, attempt := range unanswered {
		if run := observed.byExternalID[createExternalID(head, attempt)]; run != 0 {
			found = append(found, attempt)
			adopt = adopt || run == observed.latest.id
		}
	}
	if len(found) == 0 && !adopt {
		return nil, nil
	}
	latest := observed.latest
	// A run with a higher id than GitHub's latest makes the head's run uncertain, as the check of the
	// posted row after this says too, and so does a create of a success that holds the head and can
	// still land; the row says so from this commit on, so no write that fails after it leaves the
	// head confirmed.
	latest.confirmed = observed.highestID <= latest.id && !held
	latest.postedAt = now
	err := inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		for _, attempt := range found {
			if _, err := tx.Exec(ctx, `update merge_window_post_attempts set received_run_id=$2 where id=$1 and unresolved and received_run_id=0`,
				attempt, observed.byExternalID[createExternalID(head, attempt)]); err != nil {
				return err
			}
		}
		if adopt {
			if _, err := tx.Exec(ctx, `
			insert into merge_window_verdicts (repo,head_sha,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed)
			values ($1,$2,$3,$4,$5,$6,$7,$8)
			on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
				title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed`,
				repo, head, latest.id, latest.conclusion, latest.title, latest.summary, latest.postedAt, latest.confirmed); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if adopt {
		posted[head] = latest
	}
	for _, attempt := range found {
		run := observed.byExternalID[createExternalID(head, attempt)]
		e.log().Info("dispatch: merge window: found the run of a lost create", "repository", repo, "head", head, "attempt", attempt,
			"check_run", run, "adopted", run == latest.id)
	}
	return found, nil
}

func allUnread(heads []string) map[string]bool {
	unread := make(map[string]bool, len(heads))
	for _, head := range heads {
		unread[head] = true
	}
	return unread
}

type publicationObservation struct {
	latest    verdictRow
	ids       []int64
	highestID int64
	// byExternalID is each run of the history by the external_id its create sent, where it sent one.
	byExternalID map[string]int64
}

// History needs only identity fields. Do not retain large output summaries/text from every
// historical run; only the provider's actual latest response supplies verdict content.
type publicationRun struct {
	ID         int64
	Name       string
	Head       string `json:"head_sha"`
	ExternalID string `json:"external_id"`
	App        struct{ ID int64 }
}

func (r publicationRun) matches(head string, appID int64) bool {
	return r.ID > 0 && r.Name == CheckRunName && r.Head == head && r.App.ID == appID
}

// errPublicationHistoryIncomplete is a check history whose pages GitHub answered do not hold the
// number of runs its total_count names.
var errPublicationHistoryIncomplete = errors.New("GitHub's check history is incomplete")

// GitHub documents filter=latest by completed_at, not create id. Preserve that response and
// supplement it with bounded history: a later-accepted request can have an older completed_at.
// A greater id flags uncertainty only, never hosted required-check precedence. Each head's
// history is limited to ten pages and 1,000 runs, within the shared 60-request budget.
// An incomplete history is unread; it cannot authorize new success.
func (e *Evaluator) latestPublication(ctx context.Context, owner, repo, token, head string, appID int64, reads *publicationReadBudget) (publicationObservation, error) {
	var observed publicationObservation
	if appID <= 0 {
		return observed, errors.New("GitHub did not identify the check writer")
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/commits/" + url.PathEscape(head) +
		"/check-runs?check_name=" + url.QueryEscape(CheckRunName) + "&app_id=" + strconv.FormatInt(appID, 10)
	body, err := e.readPublicationPage(ctx, token, path+"&filter=latest&per_page=100", reads)
	if err != nil {
		return observed, err
	}
	var latest struct {
		Total *int `json:"total_count"`
		Runs  []struct {
			publicationRun
			Conclusion string
			Output     struct{ Title, Summary string }
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &latest); err != nil {
		return observed, err
	}
	if latest.Total == nil || latest.Runs == nil || *latest.Total != len(latest.Runs) || *latest.Total > 1 {
		return observed, errors.New("GitHub's completion-filtered check response is incomplete or ambiguous")
	}
	if len(latest.Runs) == 1 {
		run := latest.Runs[0]
		if !run.matches(head, appID) {
			return observed, errors.New("GitHub's check observation did not identify the requested App, head and check")
		}
		observed.latest = verdictRow{id: run.ID, conclusion: run.Conclusion, title: run.Output.Title, summary: summarySHA(run.Output.Summary), confirmed: true}
	}
	seen := map[int64]bool{}
	expected := -1
	observed.ids = []int64{}
	observed.byExternalID = map[string]int64{}
	err = e.GitHub.ReadListPages(ctx, token, path+"&filter=all", 100, 10,
		githubapp.PollResponseLimit, reads.take, func(body []byte) (bool, error) {
			total, runs, err := decodePublicationPage(body, head, appID)
			if err != nil {
				return false, err
			}
			if total > 1000 || (expected != -1 && total != expected) {
				return false, errors.New("GitHub's check history exceeds the bound or changed during observation")
			}
			expected = total
			for _, run := range runs {
				if seen[run.ID] {
					return false, errors.New("GitHub repeated a check run while paging its history")
				}
				seen[run.ID] = true
				observed.ids = append(observed.ids, run.ID)
				observed.highestID = max(observed.highestID, run.ID)
				if run.ExternalID != "" {
					observed.byExternalID[run.ExternalID] = run.ID
				}
			}
			if len(seen) == expected {
				return true, nil
			}
			if len(runs) == 0 || len(seen) > expected {
				return false, errPublicationHistoryIncomplete
			}
			return false, nil
		})
	if err != nil {
		return observed, err
	}
	if len(seen) != expected {
		return observed, errPublicationHistoryIncomplete
	}
	if observed.latest.id != 0 && !seen[observed.latest.id] {
		return observed, errors.New("GitHub's latest response is absent from its check history")
	}
	return observed, nil
}

func decodePublicationPage(body []byte, head string, appID int64) (int, []publicationRun, error) {
	var answer struct {
		Total *int             `json:"total_count"`
		Runs  []publicationRun `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, nil, err
	}
	if answer.Total == nil || answer.Runs == nil || *answer.Total < len(answer.Runs) || len(answer.Runs) > 100 {
		return 0, nil, errors.New("GitHub's check-run page is incomplete")
	}
	for _, run := range answer.Runs {
		if !run.matches(head, appID) {
			return 0, nil, errors.New("GitHub's check observation did not identify the requested App, head and check")
		}
	}
	return *answer.Total, answer.Runs, nil
}

func (e *Evaluator) readPublicationPage(ctx context.Context, token, path string, reads *publicationReadBudget) ([]byte, error) {
	if err := reads.take(); err != nil {
		return nil, err
	}
	// Match githubapp's existing 100-run polling bound: output.summary and output.text
	// can each carry 65,535 characters. The generic 1 MiB read rejects oversized pages.
	body, status, _, err := e.GitHub.ReadWithin(ctx, token, path, githubapp.PollResponseLimit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &githubapp.StatusError{Status: status, Body: string(body)}
	}
	return body, nil
}
