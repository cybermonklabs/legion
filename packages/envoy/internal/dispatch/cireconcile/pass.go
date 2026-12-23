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

type unreadHead struct {
	repo        string
	number      int
	sha         string
	stamped     bool
	expiresAt   pgtype.Timestamptz
	readCarried bool
}

const (
	headsQuerySelect = `
	select h.repo, h.number, h.head_sha, h.ci_read_sha is not distinct from h.head_sha, h.ci_record_expires_at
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
	unreadHeadsQuery = headsQuerySelect + ` and h.ci_read_sha is distinct from h.head_sha and ` + authoritativeRow + headsQueryOrder
	openHeadsQuery   = headsQuerySelect + ` and ` + authoritativeRow + headsQueryOrder
)

const authoritativeRow = `not exists (select 1 from pull_request_heads c
	    where lower(c.repo) = lower(h.repo) and c.number = h.number and c.repo < h.repo)`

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
		if err := rows.Scan(&head.repo, &head.number, &head.sha, &head.stamped, &head.expiresAt); err != nil {
			return nil, held, err
		}
		heads = append(heads, head)
	}
	return heads, held, rows.Err()
}

func (r *Reconciler) stampRead(ctx context.Context, writer Writer, head unreadHead, marks bool, created time.Time) {
	if marks {
		delete(r.headWaits, head.key())
	} else {
		r.headStamped(head, r.clock())
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_read_sha = $3, ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3
		  and (ci_read_sha is distinct from $3 or ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz))
	`, head.repo, head.number, head.sha, r.recordExpiry(writer, created)); err != nil {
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

func (r *Reconciler) keepExpiry(ctx context.Context, writer Writer, head unreadHead, created time.Time) {
	expires := r.recordExpiry(writer, created)
	if !expires.Valid {
		return
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)
	`, head.repo, head.number, head.sha, expires); err != nil {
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

func (r *Reconciler) leftUnstamped(ctx context.Context, writer Writer, head unreadHead) {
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
		r.keepExpiry(ctx, writer, head, created)
		return
	}
	if r.markHead(ctx, r.Pool, head) {
		r.clearExpiry(ctx, head, true)
	}
}

func (r *Reconciler) clearExpiry(ctx context.Context, head unreadHead, unstamp bool) {
	if hooks := r.hooks; hooks != nil && hooks.beforeClear != nil {
		hooks.beforeClear(head)
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_record_expires_at = null,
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

// Pass runs one reconcile pass within ctx and logs exactly one INFO line for it: the pass line
// (report), or, for a pass that could not bind the CI record writer, the line saying so. It also
// records the pass in ci_reconcile_passes (passes.go), and how the pass ended, which the line
// does not say, since a pass its caller cancelled logs the line a pass that finished logs.
//
// The pass takes up the open heads an event left unread for CI (unreadHeads), the newest event
// first, and beside the older listener, where this process knows which listener ran in the last
// MarkWindow, every open head, stamped or not (below). For each it asks the CI bucket whether the
// head's records carry it on by itself (cistore's CarriesHead, which reads them under every
// spelling of the repository's name that differs in case alone): a record a webhook marked
// (cistore's State.Webhook) that holds a check run, whose head settles or whose unfinished run the
// listener asks Dispatch to read, or GitHub Actions' suite waiting for a person to approve its
// run, which holds the head and has the listener ask for reads too. Even such a record leaves the
// head uncarried where the head's records, folded as the check states settler folds them, wait on
// an end and none of them is a marked record that itself waits on one, so no listener asks
// Dispatch to read that end. A carried head is stamped read with no GitHub call. One with no
// record, or whose records carry nothing, is read from GitHub whole (readWhole) and recorded by
// the record's own rules (record), under the name GitHub gives the repository. So a pass costs
// GitHub the heads whose record no webhook has marked or whose records' fold waits so, and nothing
// for the rest, and a process's first pass the queries and reads of its start besides. A read whose
// writes made the head's record where the bucket held none, or moved the record's snapshot, is
// named at INFO (noteRepair). A process's first pass that reads the heads it takes up first reads
// their records alone, before it takes up any, names at INFO what the bucket holds of them, and
// asks GitHub for the CI rollups of those heads, by which it orders them and reads the carried
// heads whose record lacks an end GitHub's rollup has: readStart states that order and which heads
// it reads.
//
// A head whose record a webhook marked is stamped after its read, unless its records' fold waits
// on an end and no webhook-marked record itself waits on one. That head waits as the heads below
// do. A head whose record no webhook has marked is stamped while that lasts only where its record
// overflowed, which no read mends, where the pass gives the head up (below), or, beside a listener
// that marks records, where the read was whole and its own answer shows later CI reaching the head
// without a read: the record under the writes' key, read from the bucket's leader, waits on no end
// and holds no verify stop, no status GitHub answered is pending, and every check run and suite in
// the answer names the head's pull request of the repository read, in the listener's order (a
// suite lists it, or lists no pull request and is on refs/pull/<number>/head; a run lists it, or
// lists no pull request and is in such a suite: headAnswer.namesPull), so the listener's webhooks
// of that repository bring its later check runs, or GitHub answered nothing at all
// (takeUpHead). That stamp's deadline is the record's expiry, or where the bucket holds no record
// the database's now() plus the bucket's MaxAge, seven days where the bucket keeps records for
// ever (stampAnswered), so such a head costs one read each such time while its pull request stays
// open at that commit (checkExpired). The heads it does not stamp are a fork's head whose answer
// holds a run or a suite that names no pull request, since its webhooks name none (a fork's head
// GitHub answered nothing for is stamped), a head whose run or suite lists only other pull
// requests, a head named only by another repository's pull request, a head whose CI still runs,
// whose status is pending or, where the token holds Commit statuses, whose CI posts statuses
// alone, a head whose status listing failed, and a head whose record a listener that does not
// mark records wrote last, until a webhook of the head marks it. The pass cannot tell such a
// record from one only Dispatch's reads change, so it reads the head again, and when depends on the
// listener it runs beside, which it tells, with no setting, by the newest webhook mark the
// bucket's records hold as the pass begins (readMarks, besideMarks, waits.go). Beside a listener
// that marks records, which marks every record it writes and asks Dispatch to read the heads it
// holds, the pass reads such a head again after a wait that doubles from 10 minutes to 6 hours,
// for as long as the pull request is open at that commit, and a rerun, a reopen, a workflow_run
// chain or a late App's check reaches the record at the next read. Beside a listener that writes
// no mark and asks for no read,
// only an overflowed record carries its head, and a held head whose end webhook was lost reaches
// its record only through the pass's read, so the pass reads every open head again in turn, as the
// pass that listed every open pull request did, stamped or not (openHeadsQuery): first the heads it
// has not read, the newest event first, then those it read longest ago. A process that does not
// know which listener ran in the last MarkWindow (knowsTheLastHour) reads the unread heads by that
// listener's rule and no stamped head. No pass clears the stamps of other heads: a head is stamped
// only where its records carry it (CarriesHead), where its read's answer shows later CI reaching it
// (stampAnswered) or the pass gives it up, and a stamped head whose
// read leaves records that carry nothing, or whose records are gone or no longer carry it when its
// deadline comes (checkExpired), ends unread (leaveUnread, leaveExpired), unless that read's answer
// stamps it again (stampAnswered). That round costs what
// the listing pass spent, bound by the pass's
// own bound and RequestPace: some 200 heads a pass. A head whose read failed waits the verify
// loop's wait, 1 minute doubled to 8, before it is read again: beside a listener that marks
// records at the first pass after that wait, and beside the older listener in the round, after
// every head read before its failed read, as the listing pass reached such a head only in its next
// round. One whose read no later read mends (permanentVerifyFailure) is given up for good (giveUp)
// and named at WARN: no pass takes it up again at that commit, beside either listener, and the
// issues that hold its pull request are marked. Each pass costs the bucket one read of the records
// written since the last read of them that succeeded, and the first pass of a process, or one
// whose last such read began more than MarkWindow before, the metadata of every record and the
// records written in the last MarkWindow (cistore's ReadMarks).
//
// Before it takes up the heads, a pass checks the open heads whose record is due to have left the
// bucket (checkExpired): the bucket's MaxAge runs from a key's latest put, and each head's row
// keeps when its last record goes (ci_record_expires_at), so a record the listener keeps writing is
// never looked at, and a head whose deadline has not passed costs nothing. A due head whose record
// is still there has its deadline moved on; one whose record is gone is taken up, its stamp
// cleared, and read from GitHub like any unread head, and a record the read writes marks the
// issues that hold its pull request through the record's own writes (delivery's settlement intake
// and record watch). A head the pass takes up and writes no record of -- its read failed or a
// limit stopped it, GitHub answered nothing, or the pass ended before it reached a head whose
// record was gone -- marks those issues itself where the bucket holds no record of it and it is
// still its open pull request's head (leftUnstamped, or stampAnswered where the pass stamps it from
// an empty answer), so the check states settler withdraws a
// state it computed from a record that is gone. A pass a limit on the App ends at its start, or
// one that binds no writer, still checks the due heads, with no GitHub call: under the limit it
// marks each whose record is gone, and with no bucket each whose deadline has passed
// (markDueWithoutBucket).
//
// No pass writes the record of a head that is no longer its pull request's: it checks, against the
// row that wins across the case spellings of the head's repository (authoritativeHead), that the
// head is still current before it reads GitHub, and again under the lock of the pull request's
// head before it writes what GitHub answered (writeUnderHeadLock), so a `synchronize` that moves
// the pull request while GitHub answers leaves the former head's record as it was.
//
// A pass then reads each CI-results run an event missed (readCIResultsRuns): the completed runs of
// the two CI-results workflows of each repository a project defaults to, created since the
// listing's watermark, or once each CIResultsSweepInterval since CIResultsSweepReach ago, the
// longest a run can hold a fresh report, resumed from the sweep's own position where a pass cut it
// short (readRunsOf), whose latest attempt no read is recorded of, at most CIResultsReadsPerPass
// of them, each read with the reader of CI-results runs (CIResults) under the same bound, pace and
// limits as the heads. A process's first listing of each workflow of each repository lists the
// runs of its recent window (recentSince, recentUntil) ahead of any sweep's older windows
// (readRecentRuns), and moves neither a watermark nor a sweep's resume position, so the listings
// from the watermark miss no run, the sweep still lists every run of CIResultsSweepReach in later
// passes, and no pass reads more than CIResultsReadsPerPass runs. A bound pass with a reader of
// the runs (CIResults) leaves them a share of its bound (CIResultsShare): it stops taking up heads
// once only that share is left, reads the runs, and takes up the heads it left in what remains, so
// heads a pass cannot read within its bound, as a new process's first passes hold, never keep the
// runs from being read. A rate limit ends the heads and the runs alike, and its caller's end and
// its bound end the pass where it stands. Its counts are on the pass's one line (report).
//
// PassTimeout bounds the pass; its caller owns the loop and its lease.
// On timeout the pass logs where it stopped and leaves untouched heads and runs for a later pass.
// A rate-limit record can finish after that timeout (githubapp.LimitRecordTimeout).
// A test's PassDeadline ends the pass in that bound's place.
//
// Pass binds bus.CIStateBucket (envoy_ci_state) through cistore.OpenWriter. It never creates the bucket.
// Only completed suites allowed by contracts.GithubSuiteCanHold can enter the record.
//
// Each pass is one attempt at reading GitHub (githubreads), recorded through GitHubReads when it
// ends: the GitHub client notes on it each request and each failure no caller takes as data, and
// the pass notes each head it gave up and a rate limit that ends the pass. A read the pass's own
// ending killed is none of those (cutShort), and a pass its caller cancelled, which is this
// process shutting down, records nothing. Begin also names the read as the caller kind its calls
// to GitHub are counted under, for the rate reading.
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
		r.leftUnstamped(ctx, writer, head)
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
		r.leftUnstamped(ctx, writer, head)
		return nil
	}
	if carried && !head.readCarried {
		c.recorded++
		r.stampRead(ctx, writer, head, c.marks, first.Created)
		return nil
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		r.leftUnstamped(ctx, writer, head)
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
		r.leftUnstamped(ctx, writer, head)
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, owner, name)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		r.leftUnstamped(ctx, writer, head)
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
		r.leftUnstamped(ctx, writer, head)
		return at
	}
	pull := pullHead{token: token, scope: scope, owner: owner, repo: name, number: number, sha: head.sha, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			r.leftUnstamped(ctx, writer, head)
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
	before, err := writer.ReadHead(pull.owner, pull.repo, number, head.sha)
	judged := err == nil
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
			r.leftUnstamped(ctx, writer, head)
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
		r.leftUnstamped(ctx, writer, head)
		return nil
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
		r.leftUnstamped(ctx, writer, head)
		return nil
	}
	r.stampRead(ctx, writer, head, c.marks, last.Created)
	return nil
}

func deadlineText(at pgtype.Timestamptz) string {
	if at.InfinityModifier == pgtype.Infinity {
		return "infinity"
	}
	return at.Time.UTC().Format(time.RFC3339)
}

const dueHeadsQuery = `
	select h.repo, h.number, h.head_sha, h.ci_read_sha is not distinct from h.head_sha, h.ci_record_expires_at
	from pull_request_heads h
	where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
	  and (h.ci_record_expires_at is not null or h.ci_read_sha = h.head_sha)
	  and (h.ci_record_expires_at <= now() or (h.ci_read_sha = h.head_sha and h.ci_record_expires_at is null))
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
		case exists:
			r.advanceExpiry(ctx, head, r.recordExpiry(writer, created))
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

func (r *Reconciler) advanceExpiry(ctx context.Context, head unreadHead, expires pgtype.Timestamptz) {
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads
		set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz, now() + make_interval(secs => $5::float8))
		where repo = $1 and number = $2 and head_sha = $3
	`, head.repo, head.number, head.sha, expires, Interval.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile did not move on when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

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
		r.Logger.Warn("ci reconcile did not leave unread a head whose CI record is gone", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return unreadHead{}, false
	}
	return left, true
}

func (r *Reconciler) markDueWithoutBucket(ctx context.Context, c *counts) {
	if _, err := r.Pool.Exec(ctx, `
		with due as (
		  select h.repo, h.number, h.head_sha, h.ci_record_expires_at as observed
		  from pull_request_heads h
		  where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
		    and h.ci_record_expires_at is not null and h.ci_record_expires_at <= now()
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
