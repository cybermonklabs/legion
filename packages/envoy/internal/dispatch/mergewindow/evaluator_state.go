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

var passRetry = retry.Backoff{Base: 5 * time.Second, Cap: time.Minute}

func passRetryAfter(failures int) time.Duration {
	return passRetry.Ceiling(failures + 1)
}

type passState struct {
	completed, pending string
	retryAt            time.Time
	mintRetryAt        time.Time
	mintGiveWaySince   time.Time
	failures           int
	observe            bool
	watched            time.Time
	decided            string
}

func (e *Evaluator) readPass(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string, now time.Time) (passState, error) {
	var s passState
	var retry, mintRetry, mintGiveWay *time.Time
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

// execLeaseWrite is execLeaseWrite for a statement j binds to its tables and check (bind).
func (j publicationJournal) execLeaseWrite(ctx context.Context, lease *pgxpool.Conn, query string, args ...any) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		_, err := j.exec(ctx, tx, query, args...)
		return err
	})
}

func (e *Evaluator) recordMintRetry(lease *pgxpool.Conn, m *member, retry *time.Time) {
	err := execLeaseWrite(m.ctx, lease, `insert into merge_window_passes (repo, watched_at, mint_retry_at)
		values ($1,$2,$3) on conflict (repo) do update set mint_retry_at=excluded.mint_retry_at`,
		m.repo, m.state.watched, retry)
	if err != nil {
		m.log.Error("dispatch: merge window: record the check-token mint retry", "error", err)
	}
}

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

const StackLendingChangedEventType = "merge_window.stack_lending_changed"

type StackLendingChangedPayload struct {
	Repo    string             `json:"repo"`
	Pass    int64              `json:"pass"`
	PassAt  time.Time          `json:"pass_at"`
	Lending []StackLendingEdge `json:"lending"`
}

type StackLendingEdge struct {
	Lower  int    `json:"lower"`
	Lender int    `json:"lender"`
	Stack  int    `json:"stack"`
	Trunk  string `json:"trunk"`
}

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

type repositoryToken struct {
	value   string
	expires time.Time
}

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

type publicationLease struct {
	duty.Leases
	conn *pgxpool.Conn
}

func (l *publicationLease) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := l.Leases.Acquire(ctx)
	l.conn = conn
	return conn, err
}

func (j publicationJournal) beginPublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo, head string, create, invalidate bool, hold time.Time) error {
	var held *time.Time
	if !hold.IsZero() {
		held = &hold
	}
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := j.exec(ctx, tx, `update merge_window_post_attempts set repo=$2, head_sha=$3, unresolved=true, creates_run=$4,
		success_held_until=$5, observe_after=$5 where id=$1/*check*/`, attempt, repo, head, create, held); err != nil {
			return err
		}
		if invalidate {
			if _, err := j.exec(ctx, tx, `update merge_window_verdicts set confirmed=false where repo=$1 and head_sha=$2/*check*/`, repo, head); err != nil {
				return err
			}
		}
		return nil
	})
}

func (j publicationJournal) refusePublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo, head string, invalidate, confirmed bool) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := j.exec(ctx, tx, `update merge_window_post_attempts set unresolved=false where id=$1/*check*/`, attempt); err != nil {
			return err
		}
		if invalidate {
			if _, err := j.exec(ctx, tx, `update merge_window_verdicts set confirmed=$3 where repo=$1 and head_sha=$2/*check*/`, repo, head, confirmed); err != nil {
				return err
			}
		}
		return nil
	})
}

func (j publicationJournal) confirmPublication(ctx context.Context, lease *pgxpool.Conn, attempt int64, repo, head string, row verdictRow) error {
	return inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		if err := j.storeVerdict(ctx, tx, repo, head, row, `
		insert into merge_window_verdicts (repo,head_sha,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed)
		values ($1,$2,$3,$4,$5,$6,$7,$8)
		on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
			title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed`); err != nil {
			return err
		}
		if _, err := j.exec(ctx, tx, `update merge_window_post_attempts set unresolved=false where id=$1/*check*/`, attempt); err != nil {
			return err
		}
		return nil
	})
}

func (j publicationJournal) publicationReceipt(e *Evaluator, attempt, id int64) {
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_, err := j.exec(ctx, e.Pool, `with receipt as (
		update merge_window_post_attempts set received_run_id=$2, observe_after=null
		where id=$1 and unresolved/*check*/ returning repo,head_sha)
		select pg_notify($3, repo || '/' || head_sha) from receipt`, attempt, id, j.channel())
	if err != nil {
		e.log().Error(j.logPrefix+" record an unconfirmed write's receipt", "attempt", attempt, "error", err)
	}
}

const publicationReadsPerPass = 60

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

func (j publicationJournal) observePublications(e *Evaluator, ctx context.Context, lease *pgxpool.Conn, repo, owner, name, token string, heads []string, posted map[string]verdictRow, now time.Time, reads *publicationReadBudget) (map[string]bool, bool) {
	if err := j.execLeaseWrite(ctx, lease, `update merge_window_post_attempts set
		observe_after=case when not(head_sha=any($2::text[])) then 'infinity'::timestamptz
			when received_run_id=0 and success_held_until>$3 then success_held_until
			else null::timestamptz end
		where repo=$1 and unresolved/*check*/ and (
			(head_sha=any($2::text[]) and observe_after='infinity'::timestamptz)
			or (not(head_sha=any($2::text[])) and observe_after is distinct from 'infinity'::timestamptz))`,
		repo, heads, now); err != nil {
		e.log().Error(j.logPrefix+" defer inactive publication intents", "error", err)
		return allUnread(heads), false
	}
	type observation struct {
		head          string
		receipts      []int64
		received      []int64
		knownReceipts []int64
		unanswered    []int64
		settled       []int64
		held          bool
	}
	rows, err := j.query(ctx, lease, `select a.head_sha,
		coalesce(array_agg(a.id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.received_run_id) filter (where a.received_run_id>0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id>0),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.received_run_id=0 and a.creates_run),'{}'::bigint[]),
		coalesce(array_agg(a.id) filter (where a.attempted_at<=$5 and not(a.creates_run and a.received_run_id>0)),'{}'::bigint[]),
		exists (select 1 from merge_window_post_attempts h where h.repo=$1 and h.head_sha=a.head_sha and h.unresolved/*h.check*/
			and h.received_run_id=0 and h.success_held_until>$3)
		from merge_window_post_attempts a
		where a.repo=$1 and a.head_sha=any($2::text[]) and a.unresolved/*a.check*/ and (a.observe_after is null or a.observe_after<=$3)
		group by a.head_sha order by min(coalesce(a.observe_after,'-infinity'::timestamptz)),a.head_sha limit $4`,
		repo, heads, now, publicationReadsPerPass, now.Add(-postSettled))
	if err != nil {
		e.log().Error(j.logPrefix+" read unresolved publications", "error", err)
		return allUnread(heads), false
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observation, error) {
		var o observation
		err := row.Scan(&o.head, &o.receipts, &o.received, &o.knownReceipts, &o.unanswered, &o.settled, &o.held)
		return o, err
	})
	if err != nil {
		e.log().Error(j.logPrefix+" collect unresolved publications", "error", err)
		return allUnread(heads), false
	}
	unread := map[string]bool{}
	more, err := j.query(ctx, lease, `select distinct head_sha from merge_window_post_attempts
		where repo=$1 and head_sha=any($2::text[]) and unresolved/*check*/`, repo, heads)
	if err == nil {
		var head string
		_, err = pgx.ForEachRow(more, []any{&head}, func() error {
			unread[head] = true
			return nil
		})
	}
	if err != nil {
		e.log().Error(j.logPrefix+" identify unread publication intents", "error", err)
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
			observation, readErr = j.latestPublication(e, readCtx, owner, name, token, head, appID, reads)
		}
		if readErr != nil {
			unread[head], all = true, false
			e.log().Error(j.logPrefix+" observe an unresolved publication", "head", head, "error", readErr)
			if reads.remaining < before || (appErr != nil && appAttempted) {
				if err := j.execLeaseWrite(ctx, lease, `update merge_window_post_attempts set observe_after=$3
					where repo=$1 and head_sha=$2 and unresolved/*check*/
						and (received_run_id=0 or id=any($4::bigint[]))
						and (observe_after is null or observe_after<=$5)`,
					repo, head, e.clock().Now().Add(PassInterval), o.knownReceipts, now); err != nil {
					e.log().Error(j.logPrefix+" defer a failed publication observation", "head", head, "error", err)
				}
			}
			continue
		}
		found, err := j.recoverLostCreates(e, ctx, lease, repo, head, o.unanswered, o.received, o.held, observation, posted, now)
		if err != nil {
			e.log().Error(j.logPrefix+" record the runs of lost creates", "head", head, "error", err)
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
				row.summary = ""
			}
			if err := j.execLeaseWrite(ctx, lease, `update merge_window_verdicts set confirmed=$3,summary_sha256=$4 where repo=$1 and head_sha=$2/*check*/`,
				repo, head, row.confirmed, row.summary); err != nil {
				e.log().Error(j.logPrefix+" invalidate an observed publication", "head", head, "error", err)
				unread[head], all = true, false
				continue
			}
			posted[head] = row
		}
		if err := j.execLeaseWrite(ctx, lease, `update merge_window_post_attempts set
			unresolved=not((id=any($4::bigint[]) and received_run_id=any($5::bigint[])) or id=any($6::bigint[])),
			observe_after=case when creates_run and received_run_id>0 and not(id=any($4::bigint[])) then null
				when received_run_id=0 and success_held_until>$7 then success_held_until else $3::timestamptz end
			where repo=$1 and head_sha=$2 and unresolved/*check*/`, repo, head, now.Add(PassInterval), o.receipts, observation.ids, o.settled, now); err != nil {
			e.log().Error(j.logPrefix+" schedule publication observation", "head", head, "error", err)
			unread[head], all = true, false
		} else {
			if !o.held {
				delete(unread, head)
			}
			for _, attempt := range o.unanswered {
				if slices.Contains(o.settled, attempt) && !slices.Contains(found, attempt) {
					e.log().Info(j.logPrefix+" a lost create made no run, unless an older build sent it",
						"repository", repo, "head", head, "attempt", attempt)
				}
			}
		}
	}
	return unread, all && len(unread) == 0
}

func createExternalID(head string, attempt int64) string {
	return head + ":" + strconv.FormatInt(attempt, 10)
}

func (j publicationJournal) recoverLostCreates(e *Evaluator, ctx context.Context, lease *pgxpool.Conn, repo, head string, unanswered, received []int64, held bool,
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
	latest.confirmed = observed.highestID <= latest.id && !held
	latest.postedAt = now
	err := inLeaseTx(ctx, lease, func(ctx context.Context, tx pgx.Tx) error {
		for _, attempt := range found {
			if _, err := j.exec(ctx, tx, `update merge_window_post_attempts set received_run_id=$2 where id=$1 and unresolved and received_run_id=0/*check*/`,
				attempt, observed.byExternalID[createExternalID(head, attempt)]); err != nil {
				return err
			}
		}
		if adopt {
			if err := j.storeVerdict(ctx, tx, repo, head, latest, `
			insert into merge_window_verdicts (repo,head_sha,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed)
			values ($1,$2,$3,$4,$5,$6,$7,$8)
			on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
				title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed`); err != nil {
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
		e.log().Info(j.logPrefix+" found the run of a lost create", "repository", repo, "head", head, "attempt", attempt,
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
	latest       verdictRow
	ids          []int64
	highestID    int64
	byExternalID map[string]int64
}

type publicationRun struct {
	ID         int64
	Name       string
	Head       string `json:"head_sha"`
	ExternalID string `json:"external_id"`
	App        struct{ ID int64 }
}

func (j publicationJournal) matches(r publicationRun, head string, appID int64) bool {
	return r.ID > 0 && r.Name == j.checkName && r.Head == head && r.App.ID == appID
}

var errPublicationHistoryIncomplete = errors.New("GitHub's check history is incomplete")

func (j publicationJournal) latestPublication(e *Evaluator, ctx context.Context, owner, repo, token, head string, appID int64, reads *publicationReadBudget) (publicationObservation, error) {
	var observed publicationObservation
	if appID <= 0 {
		return observed, errors.New("GitHub did not identify the check writer")
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/commits/" + url.PathEscape(head) +
		"/check-runs?check_name=" + url.QueryEscape(j.checkName) + "&app_id=" + strconv.FormatInt(appID, 10)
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
		if !j.matches(run.publicationRun, head, appID) {
			return observed, errors.New("GitHub's check observation did not identify the requested App, head and check")
		}
		observed.latest = verdictRow{id: run.ID, conclusion: run.Conclusion, title: run.Output.Title, summary: summarySHA(run.Output.Summary), confirmed: true, appID: appID}
	}
	seen := map[int64]bool{}
	expected := -1
	observed.ids = []int64{}
	observed.byExternalID = map[string]int64{}
	err = e.GitHub.ReadListPages(ctx, token, path+"&filter=all", 100, 10,
		githubapp.PollResponseLimit, reads.take, func(body []byte) (bool, error) {
			total, runs, err := j.decodePublicationPage(body, head, appID)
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

func (j publicationJournal) decodePublicationPage(body []byte, head string, appID int64) (int, []publicationRun, error) {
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
		if !j.matches(run, head, appID) {
			return 0, nil, errors.New("GitHub's check observation did not identify the requested App, head and check")
		}
	}
	return *answer.Total, answer.Runs, nil
}

func (e *Evaluator) readPublicationPage(ctx context.Context, token, path string, reads *publicationReadBudget) ([]byte, error) {
	if err := reads.take(); err != nil {
		return nil, err
	}
	body, status, _, err := e.GitHub.ReadWithin(ctx, token, path, githubapp.PollResponseLimit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &githubapp.StatusError{Status: status, Body: string(body)}
	}
	return body, nil
}
