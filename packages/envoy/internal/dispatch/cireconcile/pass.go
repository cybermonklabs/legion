package cireconcile

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// (expiresAt, ci_record_expires_at) as the pass read it, null where no deadline is kept,
// infinity where the bucket keeps records for ever, and -infinity where a clear left the head
// unread once its record was gone past its deadline; a clear of that deadline is made only where
// marks (startOrder). wholeAsked says the row's whole-read request names its head
// (ci_read_whole_sha, delivery.RequestCIWholeReads): the pass reads the head whole whatever its
// record says, marks the issues that hold its pull request, and clears the request once the
// read's writes and that mark landed. expired says the row's
// deadline had passed when the pass read the heads: the pass reads the head whole whatever its
// record says too (takeUpHead), since a record that carries a head past its deadline may be one a
// webhook made again after the bucket dropped the one before (checkExpired).
type unreadHead struct {
	repo        string
	number      int
	sha         string
	stamped     bool
	expiresAt   pgtype.Timestamptz
	readCarried bool
	wholeAsked  bool
	expired     bool
}

// up, which differ only in whether a stamped head is among them. Both answer too whether each
// head's row's deadline (ci_record_expires_at) has passed (unreadHead.expired), as it has for each
// head checkExpired left unread, and for each a clear left unread at -infinity (clearExpiry).
// move the head leaves a head the pass took up as it is. It reads too the open heads, stamped or
// not, whose whole-read request names their head (ci_read_whole_sha), whoever asked. Its plan
// reads the open rows through the partial index pull_request_heads_open_stale and filters them,
// so it never touches a closed or merged pull request.
const (
	headsQuerySelect = `
	select h.repo, h.number, h.head_sha, h.ci_read_sha is not distinct from h.head_sha, h.ci_record_expires_at,
	  h.ci_read_whole_sha is not distinct from h.head_sha, coalesce(h.ci_record_expires_at <= now(), false)
	from pull_request_heads h
	left join unnest($6::text[], $7::bigint[], $8::text[], $9::timestamptz[]) as r(repo, number, sha, read_at)
	  on r.repo = h.repo and r.number = h.number and r.sha = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha`
	headsQueryOrder = `
	  and (h.event_at is null or h.event_at <= now() - make_interval(secs => $1))
	  and not exists (
		select 1 from unnest($3::text[], $4::bigint[], $5::text[]) as w(repo, number, sha)
		where w.repo = h.repo and w.number = h.number and w.sha = h.head_sha)
	order by r.read_at nulls first, h.event_at desc nulls last, h.repo, h.number
	limit $2`
)

const (
	unreadHeadsQuery = headsQuerySelect + ` and (h.ci_read_sha is distinct from h.head_sha or h.ci_read_whole_sha = h.head_sha) and ` +
		authoritativeRow + headsQueryOrder
	openHeadsQuery = headsQuerySelect + ` and ` + authoritativeRow + headsQueryOrder
)

const authoritativeRow = `not exists (select 1 from pull_request_heads c
	    where lower(c.repo) = lower(h.repo) and c.number = h.number and c.repo < h.repo)`

// passedForGood is the deadline a clear leaves on a head it leaves unread once its record is gone
// past its deadline (clearExpiry): passed for every writer but a whole read whose writes landed.
const passedForGood = `'-infinity'::timestamptz`

// notLeftUnread is the predicate of a row h that no clear left unread at passedForGood, the rows
// the checks of the due heads read (dueHeadsQuery, markDueWithoutBucket).
const notLeftUnread = `(h.ci_read_sha = h.head_sha or h.ci_record_expires_at > ` + passedForGood + `)`

func (r *Reconciler) unreadHeads(ctx context.Context, grace time.Duration, limit int, now time.Time, marks, stamped bool) ([]unreadHead, int, error) {
	pending := r.waitingHeads(now, marks)
	held := len(pending.waitRepos)
	query := unreadHeadsQuery
	if stamped {
		query = openHeadsQuery
	}
	rows, err := r.Pool.Query(ctx, query, grace.Seconds(), limit,
		pending.waitRepos, pending.waitNumbers, pending.waitSHAs,
		pending.readRepos, pending.readNumbers, pending.readSHAs, pending.readTimes)
	if err != nil {
		return nil, held, err
	}
	defer rows.Close()
	var heads []unreadHead
	for rows.Next() {
		var head unreadHead
		if err := rows.Scan(&head.repo, &head.number, &head.sha, &head.stamped, &head.expiresAt, &head.wholeAsked, &head.expired); err != nil {
			return nil, held, err
		}
		heads = append(heads, head)
	}
	return heads, held, rows.Err()
}

// keptExpiry is the deadline stampRead and keepExpiry write on a head's row: the record's expiry
// ($4) where it is later than the row's (greatest leaves out a null, so an unknown expiry keeps
// the row's, and a row with none takes the record's), except that a deadline that has passed stays
// passed unless a read GitHub answered landed its writes ($5). A record that carries a head past
// its deadline may be one a webhook made again after the bucket dropped the one before, holding
// only the runs written since, which only such a read makes whole; until then the passed deadline
// has each pass read the head whole (checkExpired, takeUpHead).
const keptExpiry = `case when not $5::boolean and ci_record_expires_at <= now() then ci_record_expires_at
	  else greatest(ci_record_expires_at, $4::timestamptz) end`

// record that carried the head, put at created, leaves the bucket (recordExpiry), and never back,
// where landed says the stamp follows a read GitHub answered whose writes landed, or where the
// deadline has not passed (keptExpiry): a key's MaxAge runs from its latest put, so a record the
// listener wrote again lives on, and checkExpired takes the head up again once that deadline
// passes. Beside a listener that marks records (marks) the pass forgets any wait of the head;
// beside the older listener, whose round reads stamped heads too, it remembers when it took the
// head up (headStamped), so the round reads it again only after every head read before it. A
// stamp that fails is logged, and the head comes back unstamped: beside a listener that marks
// records at the next pass, which takes it up again and stamps it then, and beside the older
// listener in its round, after every head read before it.
func (r *Reconciler) stampRead(ctx context.Context, writer Writer, head unreadHead, marks bool, created time.Time, landed bool) {
	if marks {
		delete(r.headWaits, head.key())
	} else {
		r.headStamped(head, r.clock())
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_read_sha = $3, ci_record_expires_at = `+keptExpiry+`
		where repo = $1 and number = $2 and head_sha = $3
		  and (ci_read_sha is distinct from $3 or ci_record_expires_at is distinct from `+keptExpiry+`)
	`, head.repo, head.number, head.sha, r.recordExpiry(writer, created), landed); err != nil {
		r.Logger.Warn("ci reconcile did not stamp a head it took up", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

const noRecordReadAgain = 7 * 24 * time.Hour

func (r *Reconciler) stampAnswered(ctx context.Context, writer Writer, head unreadHead) (expires pgtype.Timestamptz, ok bool) {
	if ctx.Err() != nil {
		return pgtype.Timestamptz{}, false
	}
	exists, created, err := r.probeRecord(ctx, writer, head, false)
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci reconcile did not read whether the CI bucket holds a record of a head its read answered",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
		return pgtype.Timestamptz{}, false
	}
	var deadline pgtype.Timestamptz
	var age time.Duration
	if exists {
		if deadline = r.recordExpiry(writer, created); !deadline.Valid {
			return pgtype.Timestamptz{}, false
		}
	} else {
		var read bool
		if age, read = r.maxAge(writer); !read {
			return pgtype.Timestamptz{}, false
		}
		if age <= 0 {
			age = noRecordReadAgain
		}
		if ctx.Err() != nil || !r.markHead(ctx, r.Pool, head) {
			return pgtype.Timestamptz{}, false
		}
	}
	err = r.Pool.QueryRow(ctx, `
		update pull_request_heads
		set ci_read_sha = $3,
		    ci_record_expires_at = greatest(ci_record_expires_at,
		      coalesce($4::timestamptz, now() + make_interval(secs => $5::float8)))
		where repo = $1 and number = $2 and head_sha = $3
		returning ci_record_expires_at
	`, head.repo, head.number, head.sha, deadline, age.Seconds()).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Timestamptz{}, false
	}
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci reconcile did not stamp a head its read answered", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
		return pgtype.Timestamptz{}, false
	}
	delete(r.headWaits, head.key())
	return expires, true
}

// bucket (recordExpiry), and never back, without stamping it, where landed says a read GitHub
// answered landed its writes, or where the deadline has not passed (keptExpiry): a head whose
// record carries nothing is read again on the pass's wait, and the deadline is what says, once it
// passes, that a state computed from that record no longer stands (checkExpired). A write that
// fails is logged, and the record's own writes keep the deadline too (delivery's record watch).
func (r *Reconciler) keepExpiry(ctx context.Context, writer Writer, head unreadHead, created time.Time, landed bool) {
	expires := r.recordExpiry(writer, created)
	if !expires.Valid {
		return
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_record_expires_at = `+keptExpiry+`
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is distinct from `+keptExpiry+`
	`, head.repo, head.number, head.sha, expires, landed); err != nil {
		r.Logger.Warn("ci reconcile did not keep when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) giveUp(ctx context.Context, writer Writer, head unreadHead) {
	delete(r.headWaits, head.key())
	exists := false
	if owner, name, ok := r.recordName(head); ok {
		var err error
		if exists, _, err = writer.HasRecord(ctx, owner, name, strconv.Itoa(head.number), head.sha); err != nil {
			exists = true
			r.Logger.Warn("ci reconcile did not read whether the CI bucket holds a record of a head it gave up",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
	}
	if !r.stampGivenUp(ctx, head) {
		remember(&r.givenUp, head.key(), r.clock())
		return
	}
	delete(r.givenUp, head.key())
	if !exists {
		r.clearExpiry(ctx, head, false)
	}
}

func (r *Reconciler) stampGivenUp(ctx context.Context, head unreadHead) bool {
	failed := func(err error) bool {
		r.Logger.Warn("ci reconcile did not stamp a head it gave up", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return false
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return failed(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set ci_read_sha = $3, ci_gave_up_sha = $3
		where repo = $1 and number = $2 and head_sha = $3
	`, head.repo, head.number, head.sha); err != nil {
		return failed(err)
	}
	if !r.markHead(ctx, tx, head) {
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		return failed(err)
	}
	return true
}

func (r *Reconciler) forgetGivenUp(now time.Time) {
	for key, at := range r.givenUp {
		if now.Sub(at) > verifyForget {
			delete(r.givenUp, key)
		}
	}
}

// (HasRecord, under recordName). Where it does, the row's deadline is kept with that record's
// expiry (keepExpiry), moved on past a deadline that has passed only where landed says a read
// GitHub answered landed its writes: the record's own writes mark the issues that hold its pull
// request (delivery's settlement intake and record watch). Where it does not, and the row that wins
// across the case spellings of its repository still holds the head as its open pull request's, it
// marks those issues (markHead), so the check states settler withdraws a state it computed from a
// record that is gone, with no read of GitHub; and only once that mark is made does it clear the
// row's stamp and deadline, where the deadline is still the one the pass read (clearExpiry), a
// deadline that had passed left passed for good, so a pass after it marks nothing more until a
// record lands again, and the pass that reads the head next reads it whole. A check that fails is
// logged and changes nothing: a deadline that has passed stays, and the next pass checks it again.
// A pass that has ended checks nothing.
func (r *Reconciler) leftUnstamped(ctx context.Context, writer Writer, head unreadHead, landed bool) {
	if ctx.Err() != nil {
		return
	}
	var exists bool
	var created time.Time
	if owner, name, ok := r.recordName(head); ok {
		var err error
		if exists, created, err = writer.HasRecord(ctx, owner, name, strconv.Itoa(head.number), head.sha); err != nil {
			r.Logger.Warn("ci reconcile did not read whether the CI bucket holds a record of a head it wrote nothing to",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
			return
		}
	}
	if exists {
		r.keepExpiry(ctx, writer, head, created, landed)
		return
	}
	if r.markHead(ctx, r.Pool, head) {
		r.clearExpiry(ctx, head, true)
	}
}

// a writer has put on the row, keeps it. A deadline that had passed on a head it leaves unread
// (unstamp) becomes -infinity rather than null: the bucket dropped the head's record, and a
// webhook can make it again before the next read, whole and holding only the runs written since.
// No writer but a read whose writes landed moves -infinity on (keptExpiry; delivery's record watch
// and the check states settler leave a passed deadline as it is), where they would set a null one
// to that record's expiry, so the head stays expired (unreadHead.expired) and its next read is
// whole. Neither check of the due heads reads such a row (dueHeadsQuery, markDueWithoutBucket):
// the read of the unread heads takes it up, after the wait of its read. A clear that fails is
// logged; the deadline stays, and a later pass marks the head again.
func (r *Reconciler) clearExpiry(ctx context.Context, head unreadHead, unstamp bool) {
	if hooks := r.hooks; hooks != nil && hooks.beforeClear != nil {
		hooks.beforeClear(head)
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_record_expires_at = case when $5::boolean and ci_record_expires_at <= now() then `+passedForGood+` end,
		  ci_read_sha = case when $5::boolean then null else ci_read_sha end
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz
	`, head.repo, head.number, head.sha, head.expiresAt, unstamp); err != nil {
		r.Logger.Warn("ci reconcile did not clear when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

const markHeadQuery = `
	select check_states_owe_pull_request($1, $2)
	from (select w.state, w.head_sha from pull_request_heads w
	      where lower(w.repo) = lower($1) and w.number = $2
	      order by w.repo
	      limit 1) w
	where w.state = 'open' and ($3::text = '' or w.head_sha = $3::text)`

func (r *Reconciler) markHead(ctx context.Context, q execer, head unreadHead) bool {
	err := r.markPullRequest(ctx, q, head.repo, head.number, head.sha)
	if err != nil {
		r.Logger.Warn("ci reconcile did not mark the issues that hold a pull request whose head's record is gone",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return false
	}
	return true
}

func (r *Reconciler) markPullRequest(ctx context.Context, q execer, repo string, number int, sha string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := q.Exec(ctx, markHeadQuery, repo, number, sha)
	return err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type winningRow struct {
	repo    string
	state   string
	sha     string
	eventAt *time.Time
	former  bool
}

const authoritativeHeadQuery = `
	select w.repo, w.state, coalesce(w.head_sha, ''), w.event_at,
	  exists (select 1 from pull_request_former_heads f
	          where lower(f.repo) = lower($1) and f.number = $2 and f.head_sha = $3)
	from pull_request_heads w
	where lower(w.repo) = lower($1) and w.number = $2
	order by w.repo
	limit 1`

func authoritativeHead(ctx context.Context, q rowQuerier, repo string, number int, sha string) (winningRow, bool, error) {
	var row winningRow
	err := q.QueryRow(ctx, authoritativeHeadQuery, repo, number, sha).Scan(&row.repo, &row.state, &row.sha, &row.eventAt, &row.former)
	if errors.Is(err, pgx.ErrNoRows) {
		return winningRow{}, false, nil
	}
	if err != nil {
		return winningRow{}, false, err
	}
	row.former = row.former && row.sha != sha
	return row, true, nil
}

func (r *Reconciler) stillCurrent(ctx context.Context, q rowQuerier, head unreadHead) (bool, error) {
	row, found, err := authoritativeHead(ctx, q, head.repo, head.number, head.sha)
	if err != nil || !found {
		return false, err
	}
	return row.repo == head.repo && row.state == "open" && row.sha == head.sha, nil
}

func (r *Reconciler) writeUnderHeadLock(ctx context.Context, repo string, number int, sha string, check func(pgx.Tx) (bool, error), write func()) (bool, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := delivery.LockPullRequestHead(ctx, tx, repo, number); err != nil {
		return false, err
	}
	current, err := check(tx)
	if err != nil || !current {
		return false, err
	}
	if hooks := r.hooks; hooks != nil && hooks.headLocked != nil {
		hooks.headLocked(repo, number, sha)
	}
	write()
	return true, nil
}

const headLockRelease = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), headLockRelease)
	defer cancel()
	_ = tx.Rollback(rollback)
}

type recordAge struct {
	read bool
	ok   bool
	age  time.Duration
}

func (r *Reconciler) maxAge(writer Writer) (age time.Duration, ok bool) {
	if !r.recordAge.read {
		kept, err := writer.MaxAge()
		r.recordAge = recordAge{read: true, ok: err == nil, age: kept}
		if err != nil {
			r.Logger.Warn("ci reconcile did not read how long the CI bucket keeps a record", "error", err)
		}
	}
	return r.recordAge.age, r.recordAge.ok
}

func (r *Reconciler) recordExpiry(writer Writer, created time.Time) pgtype.Timestamptz {
	if created.IsZero() {
		return pgtype.Timestamptz{}
	}
	age, ok := r.maxAge(writer)
	switch {
	case !ok:
		return pgtype.Timestamptz{}
	case age <= 0:
		return pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	}
	return pgtype.Timestamptz{Time: created.Add(age), Valid: true}
}

type passHooks struct {
	expiryChecked func()
	headsListed   func(heads []unreadHead)
	headLocked    func(repo string, number int, sha string)
	beforeClear   func(head unreadHead)
}

func (r *Reconciler) leaveUnread(ctx context.Context, head unreadHead) {
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_read_sha = null
		where repo = $1 and number = $2 and head_sha = $3 and ci_read_sha = $3
	`, head.repo, head.number, head.sha); err != nil {
		r.Logger.Warn("ci reconcile did not leave unread a head whose record carries nothing", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) clearWholeRead(ctx context.Context, head unreadHead) {
	if err := delivery.ClearCIWholeRead(ctx, r.Pool, head.repo, head.number, head.sha); err != nil {
		r.Logger.Warn("ci reconcile did not clear the whole-read request of a head it read whole", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) Pass(ctx context.Context) {
	started := time.Now()
	c := counts{paced: true, marks: r.besideMarks(r.clock())}
	r.recordAge = recordAge{}
	r.serve(r.clock())
	if r.recentSince.IsZero() {
		r.recentSince = r.clock().Add(-r.period() - CIResultsRecentReach)
	}
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.CIReconcile)
	defer githubreads.Finish(caller, attempt, r.GitHubReads, r.Logger)
	var headsUntil time.Time
	if r.PassTimeout > 0 || !r.PassDeadline.IsZero() {
		bounded, done := r.PassDeadline.WithTimeout(r.deadlineClock(), ctx, r.PassTimeout)
		defer done()
		ctx = bounded
		if r.CIResults != nil && r.PassTimeout > 0 {
			headsUntil = r.deadlineClock().Now().Add(r.PassTimeout - r.PassTimeout/CIResultsShare)
		}
	}
	var at *stop
	record := r.beginPass()
	defer func() { r.endPass(record, &c, at, caller.Err() != nil) }()
	if at = r.limited(ctx, githubapp.AppScope); at != nil {
		if writer, err := r.Open(); err != nil {
			r.markDueWithoutBucket(ctx, &c)
		} else {
			r.checkExpired(ctx, writer, &c, false)
		}
		githubreads.NoteFailure(ctx, at.ended("before it took up any head"))
		r.report(&c, at, time.Since(started))
		return
	}
	writer, err := r.Open()
	if err != nil {
		r.markDueWithoutBucket(ctx, &c)
		r.Logger.Info("ci reconcile pass bound no CI record writer", "error", err)
		return
	}
	r.checkApp(ctx)
	marks := r.readMarks(ctx, writer, &c)
	now := r.clock()
	c.marks = r.besideMarks(now)
	expired := r.checkExpired(ctx, writer, &c, true)
	if hooks := r.hooks; hooks != nil && hooks.expiryChecked != nil {
		hooks.expiryChecked()
	}
	heads := r.headsToTakeUp(ctx, writer, &c, !c.marks && r.knowsTheLastHour(now), marks)
	var rest []unreadHead
	var where string
	rest, at, where = r.takeUp(ctx, writer, heads, &c, headsUntil, expired)
	if at == nil {
		at, where = r.readCIResultsRuns(ctx, &c)
	}
	if at == nil && len(rest) > 0 {
		_, at, where = r.takeUp(ctx, writer, rest, &c, time.Time{}, expired)
	}
	for _, head := range expired {
		r.leftUnstamped(ctx, writer, head, false)
	}
	if at != nil {
		githubreads.NoteFailure(ctx, at.ended("at "+where))
	}
	r.report(&c, at, time.Since(started))
}

func (r *Reconciler) headsToTakeUp(ctx context.Context, writer Writer, c *counts, stamped bool, marks bucketMarks) []unreadHead {
	r.forgetGivenUp(r.clock())
	heads, held, err := r.unreadHeads(ctx, UnreadGrace, UnreadPerPass, r.clock(), c.marks, stamped)
	c.held = held
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no unread heads", "error", err)
		}
		return nil
	}
	if !r.startRead {
		heads = r.readStart(ctx, writer, heads, c, marks)
	}
	if hooks := r.hooks; hooks != nil && hooks.headsListed != nil {
		hooks.headsListed(heads)
	}
	return heads
}

func (r *Reconciler) takeUp(ctx context.Context, writer Writer, heads []unreadHead, c *counts, until time.Time, expired map[headKey]unreadHead) (rest []unreadHead, at *stop, where string) {
	for i, head := range heads {
		if r.cutShort(ctx, c) {
			return nil, nil, ""
		}
		if !until.IsZero() && !r.deadlineClock().Now().Before(until) {
			return heads[i:], nil, ""
		}
		c.unread++
		delete(expired, head.key())
		if at := r.takeUpHead(ctx, writer, head, c); at != nil {
			return nil, at, head.repo + "#" + strconv.Itoa(head.number)
		}
	}
	return nil, nil, ""
}

// runs beside as it began (carriesHead). A head the start order marked (unreadHead.readCarried), a
// head whose row asks a whole read of it (unreadHead.wholeAsked), and a head whose row's deadline
// had passed (unreadHead.expired) is read and recorded as one whose record does not carry it,
// whatever its record says, and then stamped or left by the record after the read, as every head
// read is; once the read's writes landed, the issues that hold its pull request are marked
// (markPullRequest), whatever the writes changed, so the check states settler reads the record it
// asked for, and once that mark landed the request is cleared (clearWholeRead). Only a read whose
// writes landed moves a deadline that has passed on (stampRead, leftUnstamped). A read lists the
// head's workflow runs where its record lacks the facts of a GitHub Actions suite
// (readWorkflowRuns). A read whose writes all landed and repaired the head's record is named at
// INFO (noteRepair). A head whose records still carry nothing after its read is stamped from the
// read's answer where that answer shows later CI reaching the head without a read of the pass,
// named at INFO, beside a listener that marks records: every run and suite GitHub answered names
// the head's pull request in the repository read (headAnswer.namesPull), or GitHub answered nothing
// (headAnswer.empty), and the record under the writes' key, read from the bucket's leader, waits on
// no end and holds no verify stop (stampAnswered). Any other such head is left unread to read
// again, a stamped one among them (leaveUnread): after a wait, named at INFO, beside a listener
// that marks records, and in the round, named by no line of its own, beside the older listener,
// where such heads are some hundreds a pass. A refused verify-stop clear instead leaves the head
// with no wait, so the next pass reads it again. It answers the rate limit that ended the pass at
// this head, which leaves the head as it was, and nil for every other outcome.
func (r *Reconciler) takeUpHead(ctx context.Context, writer Writer, head unreadHead, c *counts) *stop {
	if _, held := r.givenUp[head.key()]; held {
		c.gaveUp++
		r.giveUp(ctx, writer, head)
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
	if err != nil {
		c.gaveUp++
		r.Logger.Warn("ci reconcile gave up a head whose repository name GitHub does not allow", "repository", head.repo, "pr", head.number, "error", err)
		r.giveUp(ctx, writer, head)
		return nil
	}
	number := strconv.Itoa(head.number)
	first, carried, ok := r.carriesHead(writer, owner, name, number, head, c)
	if !ok {
		r.leftUnstamped(ctx, writer, head, false)
		return nil
	}
	if carried && !head.readCarried && !head.wholeAsked && !head.expired {
		c.recorded++
		r.stampRead(ctx, writer, head, c.marks, first.Created, false)
		return nil
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		r.leftUnstamped(ctx, writer, head, false)
		return at
	}
	if current, err := r.stillCurrent(ctx, r.Pool, head); err != nil || !current {
		if err != nil && !r.cutShort(ctx, c) {
			c.failed++
			retry := r.headFailed(head, r.clock())
			r.Logger.Warn("ci reconcile did not read whether a head is still its pull request's", "repository", head.repo, "pr", head.number, "sha", head.sha,
				"retry_in", retry.String(), "error", err)
		}
		return nil
	}
	fail := func(err error) {
		githubreads.NoteFailure(ctx, err)
		if permanentVerifyFailure(err) {
			c.gaveUp++
			r.Logger.Warn("ci reconcile gave up a head: no later read of it mends its failure",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
			r.giveUp(ctx, writer, head)
			return
		}
		c.failed++
		retry := r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read a head", "repository", head.repo, "pr", head.number, "sha", head.sha,
			"retry_in", retry.String(), "error", err)
		r.leftUnstamped(ctx, writer, head, false)
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, owner, name)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		r.leftUnstamped(ctx, writer, head, false)
		return at
	}
	if err != nil {
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		r.leftUnstamped(ctx, writer, head, false)
		return at
	}
	pull := pullHead{token: token, scope: scope, owner: owner, repo: name, number: number, sha: head.sha, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			r.leftUnstamped(ctx, writer, head, false)
			return at
		}
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	if gitHubOwner, gitHubName, ok := r.learnGitHubName(head.repo, answer.suites); ok {
		pull.owner, pull.repo = gitHubOwner, gitHubName
	}
	// before is the record the read's writes are judged against (noteRepair), and the one whose
	// GitHub Actions suites' facts the read does not list again (readWorkflowRuns): the record under
	// the key the writes go to, GitHub's name for the repository, as the bucket held it before them
	before, err := writer.ReadHead(pull.owner, pull.repo, number, head.sha)
	judged := err == nil
	if err := r.readWorkflowRuns(ctx, pull, before, &answer, c); err != nil {
		if at := r.stopAt(err, scope); at != nil {
			r.leftUnstamped(ctx, writer, head, false)
			return at
		}
		return nil
	}
	c.heads++
	c.mark(pull)
	var changed, landed bool
	wrote, err := r.writeUnderHeadLock(ctx, head.repo, head.number, head.sha, func(tx pgx.Tx) (bool, error) {
		return r.stillCurrent(ctx, tx, head)
	}, func() {
		changed, landed = r.record(ctx, writer, pull, answer)
	})
	if err != nil {
		if !r.cutShort(ctx, c) {
			c.failed++
			retry := r.headFailed(head, r.clock())
			r.Logger.Warn("ci reconcile wrote nothing of a head it read: it did not hold the lock of the pull request's head",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "retry_in", retry.String(), "error", err)
			r.leftUnstamped(ctx, writer, head, false)
		}
		return nil
	}
	if !wrote {
		r.Logger.Info("ci reconcile wrote nothing of a head it read: its pull request moved on while GitHub answered",
			"repository", head.repo, "pr", head.number, "sha", head.sha)
		return nil
	}
	if changed {
		c.records++
	}
	if !landed {
		c.failed++
		r.headFailed(head, r.clock())
		r.leftUnstamped(ctx, writer, head, false)
		return nil
	}
	if head.wholeAsked {
		// The record watch marks a write that adds a suite's facts, but not one that makes the
		// record's runs whole, which a settle that asked for this read waits on. A write that
		// changed nothing can follow a pass that wrote the record whole and stopped before its
		// mark, so the issues are marked whatever this write changed, and the request stays until
		// the mark lands.
		if err := r.markPullRequest(ctx, r.Pool, head.repo, head.number, head.sha); err != nil {
			r.Logger.Warn("ci reconcile did not mark the issues that hold a pull request whose head it read whole",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		} else {
			r.clearWholeRead(ctx, head)
		}
	}
	var clearRefused bool
	if first.Stopped {
		stopped := contracts.CIHead{Owner: owner, Repo: name, Number: number, SHA: head.sha}
		var at *stop
		if clearRefused, at = r.reactivateHead(ctx, writer, stopped, first, pull, c); at != nil {
			return at
		}
		if r.cutShort(ctx, c) {
			return nil
		}
	}
	last, carried, ok := r.carriesHead(writer, pull.owner, pull.repo, number, head, c)
	if !ok {
		return nil
	}
	candidate := !carried && c.marks && !first.Stopped
	var how string
	if candidate && !answer.statusesUnread && !answer.pending() {
		switch {
		case answer.namesPull(pull.owner, pull.repo, head.number):
			how = "names_pull_request"
		case answer.empty():
			how = "empty"
		}
	}
	var after headRecord
	afterRead := false
	if (changed && judged) || how != "" {
		read := writer.ReadHead
		if how != "" {
			read = writer.ReadHeadFromLeader
		}
		var err error
		if after, err = read(pull.owner, pull.repo, number, head.sha); err == nil {
			afterRead = true
			if changed && judged {
				r.noteRepair(head, before, after)
			}
		}
	}
	if how != "" && afterRead && !after.WaitsOnAnEnd() && !after.Stopped {
		if expires, stamped := r.stampAnswered(ctx, writer, head); stamped {
			c.answered++
			r.Logger.Info("ci reconcile stamped a head from its read",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "answer", how, "expires", deadlineText(expires))
			return nil
		}
	}
	if !carried {
		c.waiting++
		if head.stamped {
			r.leaveUnread(ctx, head)
		}
		if clearRefused {
			r.headRetryNextPass(head)
			return nil
		}
		if retry := r.headUnrecorded(head, r.clock(), c.marks); retry > 0 {
			r.Logger.Info("ci reconcile reads a head again later: its record carries nothing on by itself",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "retry_in", retry.String())
		}
		r.leftUnstamped(ctx, writer, head, true)
		return nil
	}
	r.stampRead(ctx, writer, head, c.marks, last.Created, true)
	return nil
}

func deadlineText(at pgtype.Timestamptz) string {
	if at.InfinityModifier == pgtype.Infinity {
		return "infinity"
	}
	return at.Time.UTC().Format(time.RFC3339)
}

// good (ci_gave_up_sha) never comes back. Nor is a row a clear left unread at -infinity
// (clearExpiry), whose issues it marked already: the read of the unread heads takes it up whole
// (unreadHead.expired) after the wait of its read, where this check would forget that wait and,
// on a pass that reads nothing, mark it again. The row that wins across the case spellings of
// its pull request's repository is the one read (authoritativeRow), the deadline longest passed
// first.
const dueHeadsQuery = `
	select h.repo, h.number, h.head_sha, h.ci_read_sha is not distinct from h.head_sha, h.ci_record_expires_at
	from pull_request_heads h
	where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
	  and (h.ci_record_expires_at is not null or h.ci_read_sha = h.head_sha)
	  and (h.ci_record_expires_at <= now() or (h.ci_read_sha = h.head_sha and h.ci_record_expires_at is null))
	  and ` + notLeftUnread + `
	  and ` + authoritativeRow + `
	order by h.ci_record_expires_at nulls first, h.repo, h.number
	limit $1`

func (r *Reconciler) dueHeads(ctx context.Context, limit int) ([]unreadHead, error) {
	rows, err := r.Pool.Query(ctx, dueHeadsQuery, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heads []unreadHead
	for rows.Next() {
		var head unreadHead
		if err := rows.Scan(&head.repo, &head.number, &head.sha, &head.stamped, &head.expiresAt); err != nil {
			return nil, err
		}
		heads = append(heads, head)
	}
	return heads, rows.Err()
}

//   - A record still there for a stamp kept with no deadline, as a pass stamped heads before rows
//     kept one, moves the deadline to the record's expiry, and at least Interval on (advance), with
//     no read: no deadline passed, so nothing says the record was made again.
//   - A record still there after its deadline, on a pass that reads, clears the head's stamp and
//     keeps its deadline (leaveExpired), with no mark: the head is then unread, and the pass reads
//     it from GitHub whole even where the record carries it (takeUpHead, unreadHead.expired), its
//     wait forgotten; only a read whose writes landed moves the deadline on (keptExpiry). The pass
//     cannot tell apart the two records it finds so: one a webhook made again after the bucket
//     dropped the one before, which starts whole (cistore.State.RunsWhole) holding only the runs
//     written since, and one that puts the CI record watch never saw kept alive. Each costs one
//     whole read.
//   - A record still there after its deadline, on a pass that reads nothing, leaves the row as it
//     is, for a pass that reads to find the head due again.
//     head's stamp and leaves its deadline passed for good (clearExpiry), so a pass after it marks
//     nothing more and the pass that reads the head next reads it whole.
func (r *Reconciler) checkExpired(ctx context.Context, writer Writer, c *counts, reading bool) map[headKey]unreadHead {
	due, err := r.dueHeads(ctx, UnreadPerPass)
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile did not read the heads whose CI record is due to expire", "error", err)
		}
		return nil
	}
	var expired map[headKey]unreadHead
	for _, head := range due {
		if r.cutShort(ctx, c) {
			break
		}
		exists, created, err := r.probeRecord(ctx, writer, head, reading)
		switch {
		case err != nil:
			r.Logger.Warn("ci reconcile did not read whether a head's CI record is still in the bucket", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
			r.advanceExpiry(ctx, head, pgtype.Timestamptz{})
			if head.expiresAt.Valid {
				r.markHead(ctx, r.Pool, head)
			}
		case exists && !head.expiresAt.Valid:
			r.advanceExpiry(ctx, head, r.recordExpiry(writer, created))
		case exists && !reading:
		case exists:
			if _, ok := r.leaveExpired(ctx, head); ok {
				delete(r.headWaits, head.key())
			}
		case reading:
			if left, ok := r.leaveExpired(ctx, head); ok {
				delete(r.headWaits, head.key())
				remember(&expired, head.key(), left)
			}
		default:
			if r.markHead(ctx, r.Pool, head) {
				r.clearExpiry(ctx, head, true)
			}
		}
	}
	return expired
}

func (r *Reconciler) probeRecord(ctx context.Context, writer Writer, head unreadHead, reading bool) (bool, time.Time, error) {
	owner, name, ok := r.recordName(head)
	if !ok {
		return false, time.Time{}, nil
	}
	if reading && head.stamped {
		carriage, err := writer.CarriesHead(owner, name, strconv.Itoa(head.number), head.sha)
		return carriage.Carried, carriage.Created, err
	}
	return writer.HasRecord(ctx, owner, name, strconv.Itoa(head.number), head.sha)
}

func (r *Reconciler) recordName(head unreadHead) (owner, name string, ok bool) {
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
	return owner, name, err == nil
}

// and never back: a stamp kept with no deadline whose record checkExpired found, or a deadline it
// found passed whose bucket it could not read, which a later pass checks again. A write that fails
// is logged.
func (r *Reconciler) advanceExpiry(ctx context.Context, head unreadHead, expires pgtype.Timestamptz) {
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads
		set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz, now() + make_interval(secs => $5::float8))
		where repo = $1 and number = $2 and head_sha = $3
	`, head.repo, head.number, head.sha, expires, Interval.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile did not move on when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// leaveExpired leaves unread a head whose deadline checkExpired found passed, its record gone or
// still there: its row's stamp is cleared, and its deadline kept, or set to now where the row held
// none, in one write made only where the row still holds the head and the deadline the pass read,
// so a row whose deadline a writer moved on meanwhile, as another pass's read whose writes landed
// does, is left as it is. The deadline is never cleared here, so the head stays one checkExpired
// finds until a read lands its writes or a mark is made (keptExpiry, leftUnstamped). It answers
// the head as left, with the deadline the row now holds, and false where no row was written; a
// write that fails is logged.
func (r *Reconciler) leaveExpired(ctx context.Context, head unreadHead) (unreadHead, bool) {
	left := head
	left.stamped = false
	err := r.Pool.QueryRow(ctx, `
		update pull_request_heads set ci_read_sha = null, ci_record_expires_at = coalesce(ci_record_expires_at, now())
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz
		returning ci_record_expires_at
	`, head.repo, head.number, head.sha, head.expiresAt).Scan(&left.expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return unreadHead{}, false
	}
	if err != nil {
		r.Logger.Warn("ci reconcile did not leave unread a head whose CI record is gone or past its deadline", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return unreadHead{}, false
	}
	return left, true
}

// deadline longest passed first), never one whose deadline has not, never a stamp kept with none
// and never a row a clear left unread at -infinity (clearExpiry), whose deadline a move would hand
// back to the record watch, has its deadline moved Interval on and the issues that hold its pull
// request marked, in one statement, so the check states settler withdraws a state it computed
// from a record it cannot read while the bucket stays down, and marks it again each Interval
// until it can.
func (r *Reconciler) markDueWithoutBucket(ctx context.Context, c *counts) {
	if _, err := r.Pool.Exec(ctx, `
		with due as (
		  select h.repo, h.number, h.head_sha, h.ci_record_expires_at as observed
		  from pull_request_heads h
		  where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
		    and h.ci_record_expires_at is not null and h.ci_record_expires_at <= now()
		    and `+notLeftUnread+`
		    and `+authoritativeRow+`
		  order by h.ci_record_expires_at, h.repo, h.number
		  limit $1
		), advanced as (
		  update pull_request_heads h
		  set ci_record_expires_at = greatest(h.ci_record_expires_at, now() + make_interval(secs => $2::float8))
		  from due
		  where h.repo = due.repo and h.number = due.number and h.head_sha = due.head_sha
		    and h.ci_record_expires_at is not distinct from due.observed
		  returning h.repo, h.number
		)
		select check_states_owe_pull_request(advanced.repo, advanced.number) from advanced
	`, UnreadPerPass, Interval.Seconds()); err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile did not mark the heads whose CI record is due to have expired", "error", err)
		}
	}
}

func (r *Reconciler) reactivateHead(ctx context.Context, writer Writer, head contracts.CIHead, carriage headCarriage, pull pullHead, c *counts) (refused bool, at *stop) {
	evidence, at, err := r.readNamedPull(ctx, pull, c)
	if at != nil {
		return false, at
	}
	if ctx.Err() != nil {
		return false, nil
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA,
		"generation", carriage.Stop.Generation, "stream", carriage.Stream}
	if err != nil {
		r.Logger.Warn("ci reconcile kept a verify stop: its named pull request read was inconclusive",
			append(append(fields, evidence.fields()...), "error", err)...)
		return false, nil
	}
	if evidence.state != "open" || evidence.sha != head.SHA {
		return false, nil
	}
	cleared, err := writer.ClearVerifyStop(ctx, head, carriage.Stop, carriage.Stream)
	if err != nil {
		r.Logger.Warn("ci reconcile did not reactivate a stopped head", append(fields, "error", err)...)
		return streamChanged(err), nil
	}
	if cleared {
		r.Logger.Info("ci reconcile reactivated a stopped head", append(fields, evidence.fields()...)...)
	}
	return !cleared, nil
}

func (r *Reconciler) readMarks(ctx context.Context, writer Writer, c *counts) bucketMarks {
	now := r.clock()
	marks, err := writer.ReadMarks(ctx, now, now.Add(-MarkWindow), r.markCursor)
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile did not read the webhook marks of the CI bucket", "error", err)
		}
		return bucketMarks{}
	}
	c.marksRead = true
	r.markCursor = marks.Cursor
	at := marks.Newest
	if at.After(now) {
		at = now
	}
	if at.After(r.markedAt) {
		r.markedAt = at
	}
	return marks
}

func (r *Reconciler) carriesHead(writer Writer, owner, repo, number string, head unreadHead, c *counts) (carriage headCarriage, carried, ok bool) {
	carriage, err := writer.CarriesHead(owner, repo, number, head.sha)
	if err != nil {
		c.failed++
		r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read whether a head's CI record carries it", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return headCarriage{}, false, false
	}
	if c.marks {
		return carriage, carriage.Carried, true
	}
	return carriage, carriage.Overflowed && !carriage.Stopped, true
}

func (r *Reconciler) noteRepair(head unreadHead, before, after headRecord) {
	if !after.Found || (before.Found && before.Snapshot() == after.Snapshot()) {
		return
	}
	r.Logger.Info("ci reconcile repaired a head's CI record", "repository", head.repo, "pr", head.number, "sha", head.sha)
}

func (r *Reconciler) githubName(row string) string {
	if known, ok := r.githubNames[row]; ok {
		return known
	}
	return row
}

func (r *Reconciler) learnGitHubName(row string, suites []github.CheckSuite) (owner, name string, ok bool) {
	for i := range suites {
		fullName := suites[i].Repository.GetFullName()
		owner, name, err := refs.SplitGitHubRepo(fullName)
		if err != nil {
			continue
		}
		remember(&r.githubNames, row, fullName)
		return owner, name, true
	}
	return "", "", false
}

func (r *Reconciler) cutShort(ctx context.Context, c *counts) bool {
	if ctx.Err() == nil {
		return false
	}
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}
