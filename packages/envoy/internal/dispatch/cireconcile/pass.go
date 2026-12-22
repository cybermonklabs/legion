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

// unreadHead is one open pull request's head the pass takes up, as pull_request_heads stores it:
// the repository under the row's name, the pull request's number, the head commit, whether a
// pass stamped the row at that commit (stamped), which only the read beside the older listener
// takes up (openHeadsQuery), and when the row says the head's record leaves the CI bucket
// (expiresAt, ci_record_expires_at) as the pass read it, null where no deadline is kept and
// infinity where the bucket keeps records for ever; a clear of that deadline is made only where
// the row still holds the value read (clearExpiry). The row's name is the one its writer keyed it
// by, which can be lower-cased (a read-through keys its rows by the repository a check's issue
// resolves to, which Dispatch stores lowercased), while every CI record is keyed by the name GitHub
// gives the repository, in GitHub's case (cistore.Key does not lower-case); so the pass keys
// records by GitHub's name, which a head's read answers (githubName). readCarried says the pass
// reads the head whole even where its record carries it (takeUpHead): the record waits on an end
// that GitHub's CI rollup of the head says has come, which only a process's first pass learns and
// marks (startOrder).
type unreadHead struct {
	repo        string
	number      int
	sha         string
	stamped     bool
	expiresAt   pgtype.Timestamptz
	readCarried bool
}

// headsQuerySelect and headsQueryOrder are the parts of the two reads of the heads a pass takes
// up, which differ only in whether a stamped head is among them.
//
// unreadHeadsQuery reads the open heads no pass has taken up since an event moved them: a row
// whose ci_read_sha is not its head_sha. Every write of a row's head -- the `pull_request` event's,
// the delivery reconcile's read, a read-through -- moves head_sha and leaves ci_read_sha where it
// was, so a new head commit is unread with no writer having to say so, and a write that does not
// move the head leaves a head the pass took up as it is. The partial index of migration
// 20261130021129, pull_request_heads_ci_unread, holds exactly the rows its where clause reads, so
// the read never touches a head a pass has taken up, nor a closed or merged pull request.
// openHeadsQuery reads every open head, stamped or not, as the pass that listed every open pull
// request read every open head at each pass; it reads the open rows through the partial index
// pull_request_heads_open_stale, and its order sorts them rather than reading them in an index's
// order. Neither reads a head the pass gave up for good (ci_gave_up_sha, giveUp), nor a row that
// another row of its pull request wins over across the case spellings of its repository
// (authoritativeRow), so a second spelling of one name takes no place of the $2 a pass takes up.
//
// In both, a head is taken up only once its event is $1 seconds old (UnreadGrace), so its own
// check runs' webhooks have reached the listener first. The heads the pass waits on (waits.go),
// named by the arrays $3, $4 and $5, are left out, their repository compared without case, as the
// rows that win across its spellings are chosen (authoritativeRow), so a head waiting holds no
// place of the $2 a pass takes up whichever spelling of its repository the row or the reader that
// met its limit names. Of the heads the pass has not read, the newest event comes first, beside either
// listener, so a head just pushed is read at the next pass however many heads older events left
// unread: a new process, which waits on no head yet, reads the heads pushed since the heads the
// process before it waited on ahead of those, rather than spending its bound on them first. Beside
// a listener that writes no mark the heads the pass read before that are due again are named,
// each with when it read it, by the arrays $6, $7, $8 and $9, and come after every head the pass
// has not read, the one read longest ago first, so a round of passes reaches each head before it
// reads one again. Beside a listener that marks records those arrays are empty and every read_at
// is null.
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
		where lower(w.repo) = lower(h.repo) and w.number = h.number and w.sha = h.head_sha)
	order by r.read_at nulls first, h.event_at desc nulls last, h.repo, h.number
	limit $2`
)

// unreadHeadsQuery and openHeadsQuery are the two reads of the heads (above).
const (
	unreadHeadsQuery = headsQuerySelect + ` and h.ci_read_sha is distinct from h.head_sha and ` + authoritativeRow + headsQueryOrder
	openHeadsQuery   = headsQuerySelect + ` and ` + authoritativeRow + headsQueryOrder
)

// authoritativeRow is the condition that row h of pull_request_heads is the one row of its pull
// request that wins across the case spellings of its repository: no other row of the pull request
// -- one of the same number whose repository is the same name compared without case -- comes
// before it in the order of the repository. That is the order check_states_owe_pull_request and
// authoritativeHead read a pull request's rows in, so a read bounded by a LIMIT never spends a
// place on a second spelling of one name that differs in case alone.
const authoritativeRow = `not exists (select 1 from pull_request_heads c
	    where lower(c.repo) = lower(h.repo) and c.number = h.number and c.repo < h.repo)`

// unreadHeads reads at most limit heads for the pass to take up, whose event is at least grace
// old: the open heads an event left unread for CI (unreadHeadsQuery), and with stamped every open
// head, those a pass stamped included (openHeadsQuery), the newest event first. It leaves out the
// heads the pass waits on at now beside a listener that marks records or not (marks), those the
// holds of shared (heldHeads, read at now) hold among them, and beside the older listener takes
// the heads it read before after the rest. It answers how many heads it left out.
func (r *Reconciler) unreadHeads(ctx context.Context, grace time.Duration, limit int, now time.Time, marks, stamped bool, shared []heldKey) ([]unreadHead, int, error) {
	pending := r.waitingHeads(now, marks, shared)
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

// stampRead marks head taken up: its row's ci_read_sha becomes the head it was taken up at, and
// only where the row still holds that head, so a head an event moved since the pass read the row
// stays unread for the next pass, and a stamped head the round beside the older listener takes up
// again costs no write unless its deadline moves. Its row's ci_record_expires_at moves to when the
// record that carried the head, put at created, leaves the bucket (recordExpiry), and never back:
// a key's MaxAge runs from its latest put, so a record the listener wrote again lives on, and
// checkExpired takes the head up again once that deadline passes. Beside a listener that marks
// records (marks) the pass forgets any wait of the head; beside the older listener, whose round
// reads stamped heads too, it remembers when it took the head up (headStamped), so the round
// reads it again only after every head read before it. A stamp that fails is logged, and the
// head comes back unstamped: beside a listener that marks records at the next pass, which takes
// it up again and stamps it then, and beside the older listener in its round, after every head
// read before it.
func (r *Reconciler) stampRead(ctx context.Context, writer Writer, head unreadHead, marks bool, created time.Time) {
	if marks {
		delete(r.headWaits, head.key())
	} else {
		r.headStamped(head, r.clock())
	}
	// greatest leaves out a null, so an unknown deadline ($4 null) keeps the row's, and a row
	// with none takes the record's.
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_read_sha = $3, ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3
		  and (ci_read_sha is distinct from $3 or ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz))
	`, head.repo, head.number, head.sha, r.recordExpiry(writer, created)); err != nil {
		r.Logger.Warn("ci reconcile did not stamp a head it took up", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// noRecordReadAgain is how long a head stamped from its read with no record waits for its next
// read where the bucket keeps records for ever (stampAnswered): the seven days production's CI
// bucket keeps a record (internal/bus/stream.go), so a fork's head GitHub answered nothing for
// whose CI starts later with no push is read within that time.
const noRecordReadAgain = 7 * 24 * time.Hour

// stampAnswered stamps head read from what its read of GitHub answered (takeUpHead): an answer
// that shows later CI reaching the head with no read of the pass, though the head's records carry
// nothing. It answers the deadline the row now holds; ok is false where it wrote nothing, which
// leaves the head to the pass's wait (leftUnstamped, waits.go).
//
// The deadline is when the pass reads the head again (checkExpired), and only moves later
// (greatest, as stampRead's). Where the bucket holds a record of the head (HasRecord, under every
// spelling of the repository's name), it is that record's expiry (recordExpiry), as stampRead
// writes it. Where it holds none, it is the database's now() plus the bucket's MaxAge, or plus
// noRecordReadAgain where the bucket keeps records for ever, since a head with no record has no
// expiry to wait for and still needs a next read: dueHeadsQuery compares the deadline with the
// database's clock, on which a deadline of the process's clock can already have passed, and it
// takes a stamp with no deadline at once, which would read the head again at the next pass. On
// such a row the deadline names no record's expiry: it is when the pass reads the head again.
// The issues that hold the pull request are marked first (markHead), as leftUnstamped marks
// them at a read that brings no record, so the check states settler withdraws a state computed
// from a record that is gone. It writes no stamp where the pass has ended, where a read of the
// bucket or of MaxAge fails, where the mark fails, where the record's expiry is unknown, where
// the write fails, and where the row no longer holds the head (a push moved it). A failed read of
// the bucket, of MaxAge or of the mark, and a failed write, are logged, unless the pass itself ended.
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
	// deadline is the record's expiry, or infinity where the bucket keeps records for ever, and null
	// where the row's deadline is the database's now() plus age: when the pass reads a head with no
	// record again.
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

// keepExpiry moves the deadline of head's row to when its record, put at created, leaves the
// bucket (recordExpiry), and never back, without stamping it: a head whose record carries nothing
// is read again on the pass's wait, and the deadline is what says, once it passes, that a state
// computed from that record no longer stands (checkExpired). A write that fails is logged, and
// the record's own writes keep the deadline too (delivery's record watch).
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

// giveUp stamps head given up for good, for a failure no later read of it mends: its row's
// ci_read_sha and ci_gave_up_sha both become its head, so neither read of the heads
// (unreadHeadsQuery, openHeadsQuery) nor checkExpired takes it up again at that commit, while
// every other stamped head stays one checkExpired reads again once its record expires. The pass
// forgets any wait of the head. In the stamp's own transaction, while the row that wins across the
// case spellings of its repository still holds the head as its open pull request's (markHead), it
// marks the issues that hold the pull request, whether or not the bucket holds a record of the
// head: with none, the check states settler withdraws a state it computed from a record that is
// gone; with one, a webhook's that came before the refusal, the settler sees the head given up and
// keeps the expiry of that record itself, which no pass reads again. The stamp and the mark commit
// together or not at all (stampGivenUp), since nothing reads a head given up again: a write that
// fails is logged, neither stands, and the head stays as the pass took it up, which a later pass
// takes up again. The pass remembers it (givenUp), and that later pass gives it up again at once,
// with no read of GitHub, whose refusal no read mends; the memory is this process's own, so after
// a restart, or a move of the lease, the head costs one read more before it is given up again.
// Only where the bucket holds no record of the head, which it asks before the stamp, and once the
// stamp and the mark have committed, is the row's deadline cleared (clearExpiry).
func (r *Reconciler) giveUp(ctx context.Context, writer Writer, head unreadHead) {
	delete(r.headWaits, head.key())
	delete(r.carriedRepairs, head.key())
	// A name GitHub does not allow names no record (recordName).
	exists := false
	if owner, name, ok := r.recordName(head); ok {
		var err error
		if exists, _, err = writer.HasRecord(ctx, owner, name, strconv.Itoa(head.number), head.sha); err != nil {
			// The record is unknown, so the deadline stays for the settler to read.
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

// stampGivenUp writes giveUp's stamp of head and its mark of the issues that hold head's pull
// request (markHead) in one transaction, and reports whether both committed. A write that fails
// is logged, and the transaction is rolled back, so neither stands.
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

// forgetGivenUp forgets each head givenUp remembers from more than verifyForget before now, which
// no pass has taken up since: its pull request closed or moved to another commit, or another
// process gave it up.
func (r *Reconciler) forgetGivenUp(now time.Time) {
	for key, at := range r.givenUp {
		if now.Sub(at) > verifyForget {
			delete(r.givenUp, key)
		}
	}
}

// leftUnstamped is every way out of takeUpHead but a give-up that leaves head unstamped, and the
// end of a pass for each head whose record had expired that it did not reach (checkExpired): a
// read that failed or that a rate limit stopped, a write of what GitHub answered that did not
// land, and a read whose record carries nothing after it and whose answer the pass does not stamp
// the head by (takeUpHead). It asks the bucket whether it holds a record of the head at all
// (HasRecord, under recordName). Where it does, the row's deadline moves to that record's expiry
// (keepExpiry): the record's own writes mark the issues that hold its pull request (delivery's
// settlement intake and record watch). Where it does not, and the row that wins across the case
// spellings of its repository still holds the head as its open pull request's, it marks those
// issues (markHead), so the check states settler withdraws a state it computed from a record that
// is gone, with no read of GitHub; and only once that mark is made does it clear the row's stamp
// and deadline, where the deadline is still the one the pass read (clearExpiry), so a pass after
// it marks nothing more until a record lands again. A check that fails is logged and changes
// nothing: a deadline that has passed stays, and the next pass checks it again. A pass that has
// ended checks nothing.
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

// clearExpiry clears the deadline of head's row once a mark of its pull request's issues is made
// (markHead), and with unstamp its stamp too, only where the row still holds head and the deadline
// the pass read (unreadHead.expiresAt): a record that landed again meanwhile, whose later deadline
// a writer has put on the row, keeps it. A clear that fails is logged; the deadline stays, and a
// later pass marks the head again.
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

// markHeadQuery marks every issue that holds pull request $2 of the repository $1 names
// (check_states_owe_pull_request, which marks only where the row that wins across the case
// spellings of its repository is open), where that row, the first of the rows under $1 compared
// without case in the order of the repository, holds the commit $3, or any commit where $3 is
// empty. It answers a row where it marked.
const markHeadQuery = `
	select check_states_owe_pull_request($1, $2)
	from (select w.state, w.head_sha from pull_request_heads w
	      where lower(w.repo) = lower($1) and w.number = $2
	      order by w.repo
	      limit 1) w
	where w.state = 'open' and ($3::text = '' or w.head_sha = $3::text)`

// markHead marks the issues that hold head's pull request where the row that wins across the case
// spellings of its repository still holds head as its open pull request's head (markPullRequest),
// through q, the pool or a transaction, and reports whether the mark, or the finding that none is
// owed, is made: false where the write failed, which is logged.
func (r *Reconciler) markHead(ctx context.Context, q execer, head unreadHead) bool {
	err := r.markPullRequest(ctx, q, head.repo, head.number, head.sha)
	if err != nil {
		r.Logger.Warn("ci reconcile did not mark the issues that hold a pull request whose head's record is gone",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return false
	}
	return true
}

// markPullRequest marks every issue that holds pull request number of repo, attributed or linked,
// as owed a settle of its check states (markHeadQuery), through q, the pool or a transaction:
// where the row that wins across the case spellings of repo is open and, unless sha is "", holds
// sha as its head. A Reconciler with no Pool marks nothing.
func (r *Reconciler) markPullRequest(ctx context.Context, q execer, repo string, number int, sha string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := q.Exec(ctx, markHeadQuery, repo, number, sha)
	return err
}

// rowQuerier is the pool or a transaction, either of which reads a pull request's winning row
// (authoritativeHead).
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// execer is the pool or a transaction, either of which marks a pull request's issues
// (markPullRequest).
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// winningRow is the row of a pull request that wins across the case spellings of its repository
// (authoritativeHead): the name it is stored under, its state, its head, when the event that wrote
// it happened, and whether the commit asked is a former head of the pull request (a head a
// `synchronize` push of its current open lifetime replaced, pull_request_former_heads) that is not
// its head now.
type winningRow struct {
	repo    string
	state   string
	sha     string
	eventAt *time.Time
	former  bool
}

// authoritativeHeadQuery reads the row of pull request $2 that wins across the case spellings of
// $1: the first in the order of the repository, the order of authoritativeRow and
// check_states_owe_pull_request. It reads whether $3 is a former head of the pull request under
// any of those spellings.
const authoritativeHeadQuery = `
	select w.repo, w.state, coalesce(w.head_sha, ''), w.event_at,
	  exists (select 1 from pull_request_former_heads f
	          where lower(f.repo) = lower($1) and f.number = $2 and f.head_sha = $3)
	from pull_request_heads w
	where lower(w.repo) = lower($1) and w.number = $2
	order by w.repo
	limit 1`

// authoritativeHead reads the one row of pull request number of repo that wins across the case
// spellings of repo, before anything of it is tested, and whether sha is a former head of it: a
// mixed-case request, or a second row under another case, never answers for the pull request. It
// answers false where Dispatch holds no row of it.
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

// stillCurrent reports whether head is still the head of its open pull request by the row that
// wins across the case spellings of its repository (authoritativeHead): that row is head's own,
// open, at head's commit. A head that moved on, a pull request that closed or merged, and a row
// another spelling's row wins over all answer false, and the pass writes nothing of them.
func (r *Reconciler) stillCurrent(ctx context.Context, q rowQuerier, head unreadHead) (bool, error) {
	row, found, err := authoritativeHead(ctx, q, head.repo, head.number, head.sha)
	if err != nil || !found {
		return false, err
	}
	return row.repo == head.repo && row.state == "open" && row.sha == head.sha, nil
}

// writeUnderHeadLock runs write while it holds the lock every write of pull request number's
// head row takes (delivery.LockPullRequestHead, under repo, the name of its repository, which the
// lock keys in lower case), once check, the final check of whether the head sha is still one to
// write, read in the lock's own transaction, answers true; and answers whether write ran. So a
// head move and the write of a read of the head it moved from come one after the other: either the
// write ends while the head is still current, before the move can commit, or the move commits
// first and nothing is written. That holds for a check that reads the rows; the verify loop's
// check answers true with no read where it could read the rows neither before GitHub was asked nor
// under the lock (Verify), as a process with no rows writes. The lock is let go once write
// returns; a write the caller gave up on that still lands on the NATS server after it returned is
// the one write it does not order (the accepted boundary of this serialization: such a write lands
// on the former head as a late webhook does). No GitHub request is made while it is held.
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

// headLockRelease bounds the rollback that lets a head's lock go (rollbackOnItsOwnContext): the
// transaction holds the lock and a read, so ending it is one round trip.
const headLockRelease = 2 * time.Second

// rollbackOnItsOwnContext ends tx on a context of its own, so the lock it holds is let go even
// where the caller's context has ended, which is when pgx would otherwise destroy the connection
// rather than end the transaction on it.
func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), headLockRelease)
	defer cancel()
	_ = tx.Rollback(rollback)
}

// recordAge is the bucket's MaxAge as one pass reads it (Writer.MaxAge), once, at its first need:
// how long the bucket keeps a key after its latest put, zero or less where it keeps it for ever.
// ok is false where the read failed, which leaves every deadline the pass would write unwritten.
type recordAge struct {
	read bool
	ok   bool
	age  time.Duration
}

// maxAge is the bucket's MaxAge as this pass read it once (Writer.MaxAge, memo in r.recordAge): how
// long the bucket keeps a key after its latest put, zero or less where it keeps it for ever. ok is
// false where the read failed, which is named at WARN once a pass.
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

// recordExpiry is when a record whose latest put was at created leaves the bucket: created plus
// the bucket's MaxAge (maxAge), infinity where the bucket keeps records for ever, and null (not
// Valid) where created is unknown or the pass could not read MaxAge, which a write of a deadline
// then leaves as it was (greatest leaves out a null).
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

// passHooks are a test's pauses inside a pass and a verify read, each run on the goroutine of
// the pass or the read at the moment it names. A nil field pauses nowhere.
type passHooks struct {
	// expiryChecked runs once a normal pass has checked the heads whose record is due to have
	// expired (checkExpired), before it lists the heads it takes up.
	expiryChecked func()
	// headsListed runs once a pass has listed the heads it takes up, before the first of them.
	headsListed func(heads []unreadHead)
	// headLocked runs while the lock of a pull request's head is held (writeUnderHeadLock), after
	// the final check found the head still one to write and before the write.
	headLocked func(repo string, number int, sha string)
	// beforeClear runs after the mark of a head whose record is gone, before the clear of its
	// deadline (clearExpiry).
	beforeClear func(head unreadHead)
	// ledgerRead runs at each read of the shared rate limits (limited), with the scopes it reads,
	// before the read.
	ledgerRead func(scopes []string)
}

// leaveUnread clears the stamp of one stamped head whose read left a record that carries nothing,
// only where the row still holds that head and that stamp, so the head ends unread as a head the
// pass read and left unread does: beside a listener that marks records, a pass reads it again on
// its doubling wait, or at the next pass after a refused verify-stop clear (headRetryNextPass).
// The record the pass has just read decides it, for that one head. A clear that fails is logged;
// the head stays stamped, and the round beside the older listener reads it again.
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
	// The period counts as served before anything can end the pass, a limit in force or a writer
	// that does not bind among them (serve).
	r.serve(r.clock())
	// The process's first pass fixes where its recent listings start (recentSince).
	if r.recentSince.IsZero() {
		r.recentSince = r.clock().Add(-r.period() - CIResultsRecentReach)
	}
	// The context the caller handed this pass, kept before the pass's own bound goes on it. Its
	// cancellation is the process shutting down, which the row records apart from the bound
	// (passOutcome). It is what the attempt is recorded on, so a pass cut by its own bound is
	// recorded and one cut by the shutdown is not.
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.CIReconcile)
	defer githubreads.Finish(caller, attempt, r.GitHubReads, r.Logger)
	// headsUntil is the moment on the pass's clock the heads leave the rest of the bound to the
	// CI-results runs (CIResultsShare), a share of PassTimeout, and zero, which leaves the heads the
	// whole bound, for a pass with no PassTimeout or no reader of CI-results runs.
	var headsUntil time.Time
	if r.PassTimeout > 0 || !r.PassDeadline.IsZero() {
		bounded, done := r.PassDeadline.WithTimeout(r.deadlineClock(), ctx, r.PassTimeout)
		defer done()
		ctx = bounded
		if r.CIResults != nil && r.PassTimeout > 0 {
			headsUntil = r.deadlineClock().Now().Add(r.PassTimeout - r.PassTimeout/CIResultsShare)
		}
	}
	// The row this pass leaves behind, opened before it reads anything and closed on every way
	// out below, on a context detached from the pass's own (duty.LeaseCall).
	var at *stop
	record := r.beginPass()
	defer func() { r.endPass(record, &c, at, caller.Err() != nil) }()
	// A limit in force ends the pass before it reads GitHub: the App's budget is shared, and a
	// process that waits out a limit another met is why it is recorded at all. The heads whose
	// record is gone are marked all the same, which asks GitHub nothing.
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
	// The writer is bound for this pass alone, never kept for the next: when nats.go gives up on
	// a connection the bus dials a replacement and installs it under the client, and a writer
	// held from before that would write through the connection nats.go gave up on.
	writer, err := r.Open()
	if err != nil {
		// The listener makes the CI bucket and Dispatch's NATS connects in the background, and
		// every pass binds the writer afresh, so a pass before either, or one while NATS is down,
		// is no fault: it takes up nothing, logs no pass line, and a later pass binds the writer
		// again. Its row is closed as complete with every count at zero. A head whose deadline
		// has passed is marked all the same, so a state computed from its record is withdrawn
		// while the bucket cannot be read.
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
	// The heads until headsUntil, then the CI-results runs, then the heads headsUntil left, in what
	// is left of the bound. A rate limit on the App's budget, or on an installation's own, ends all
	// three where it stands. A hold on one of an installation's windows ends the heads of that
	// installation alone, in both head phases (windowHeld), and the pass goes on with the rest.
	var rest []unreadHead
	var where string
	windowHeld := map[int64]bool{}
	rest, at, where = r.takeUp(ctx, writer, heads, &c, headsUntil, expired, windowHeld)
	if at == nil {
		at, where = r.readCIResultsRuns(ctx, &c)
	}
	if at == nil && len(rest) > 0 {
		_, at, where = r.takeUp(ctx, writer, rest, &c, time.Time{}, expired, windowHeld)
	}
	// A head whose record was gone that a rate limit stopped the pass short of marks the issues
	// that hold its pull request now, so no state computed from a record that is gone waits for a
	// later pass (leftUnstamped); a pass that its own bound ended marks nothing, and leaves the
	// head's deadline passed for the next pass to find.
	for _, head := range expired {
		r.leftUnstamped(ctx, writer, head)
	}
	if at != nil {
		// A limit GitHub answered is noted already by the client, and stays the cause; a limit
		// the pass read from the shared ledger is noted here alone.
		githubreads.NoteFailure(ctx, at.ended("at "+where))
	}
	r.report(&c, at, time.Since(started))
}

// headsToTakeUp reads the heads one pass takes up (unreadHeads), at most UnreadPerPass of them. It
// chooses them by the listener the pass runs beside once its read of the marks ended
// (counts.marks), and with stamped, beside the older listener where this process knows which
// listener ran in the last MarkWindow, it takes up the stamped open heads too (openHeadsQuery). A
// process that does not know takes up the unread heads by the older listener's rule, which stamps
// none that a marked record carries, and no stamped head. It first forgets the give-ups that did
// not commit that no pass has taken up for long enough (forgetGivenUp). A read of them that fails
// is named at WARN and takes up nothing. The process's first read of them that succeeds is
// followed by the start read of their records (readStart), with what this pass's read of the marks
// answered, and that pass takes the heads up in the order the start read answers, which readStart
// states. A later pass runs the start read again for the heads it takes up whose rollup a rate
// limit kept a start read from asking about, once that limit has ended (dueRollups), and keeps its
// own order. Every pass reads whole each head a start read marked to repair (carriedRepairs), and
// forgets a repair of a head no read of the heads has listed for long enough (forgetRepairs). The
// heads are chosen, the repairs listed and the repairs forgotten at one moment, the pass's clock as
// it reads the heads, against one snapshot of the shared holds read then: a hold that ends while
// the start read asks GitHub left its head out of this pass's heads, and keeps its repair until a
// pass that can list the head.
func (r *Reconciler) headsToTakeUp(ctx context.Context, writer Writer, c *counts, stamped bool, marks bucketMarks) []unreadHead {
	at := r.clock()
	r.forgetGivenUp(at)
	shared := r.heldHeadsAt(at)
	heads, held, err := r.unreadHeads(ctx, UnreadGrace, UnreadPerPass, at, c.marks, stamped, shared)
	c.held = held
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no unread heads", "error", err)
		}
		return nil
	}
	if !r.startRead {
		heads = r.readStart(ctx, writer, heads, c, marks)
	} else if due := r.dueRollups(heads, r.clock()); len(due) > 0 {
		r.readStart(ctx, writer, due, c, marks)
	}
	for i := range heads {
		if _, repair := r.carriedRepairs[heads[i].key()]; repair {
			heads[i].readCarried = true
			r.carriedRepairs[heads[i].key()] = at
		}
	}
	r.forgetRepairs(at, shared)
	if hooks := r.hooks; hooks != nil && hooks.headsListed != nil {
		hooks.headsListed(heads)
	}
	return heads
}

// forgetRepairs forgets each repair of a head (carriedRepairs) that no read of the heads has listed
// for heldForget by now and that the pass waits on no more: the head closed, moved to another
// commit, or another process stamped it, so no pass takes it up again. A head the pass still waits
// on is kept, whether by its own wait (headWaits) or by one of the holds of shared, the snapshot of
// the holds another reader of the head met (heldHeads, the verify loop's among them) that left it
// out of the read of the heads, a hold of any length: the read lists the head again once the wait
// ends. It reads nothing, of GitHub or the database.
func (r *Reconciler) forgetRepairs(now time.Time, shared []heldKey) {
	if len(r.carriedRepairs) == 0 {
		return
	}
	held := make(map[heldKey]bool, len(shared))
	for _, key := range shared {
		held[key] = true
	}
	for key, listed := range r.carriedRepairs {
		if now.Sub(listed) <= heldForget {
			continue
		}
		if _, waits := r.headWaits[key]; waits || held[heldKeyOf(key.repo, strconv.Itoa(key.number), key.sha)] {
			continue
		}
		delete(r.carriedRepairs, key)
	}
}

// takeUp takes up heads in turn (takeUpHead), until the last of them, the pass's own bound, a rate
// limit or, where until is not zero, the moment until on the pass's clock (deadlineClock), which
// leaves a share of the bound to the CI-results runs (Pass). It answers the heads until left, which
// the pass takes up after the runs, and the limit that ended the pass with the head it ended at.
// A head under way at until is taken up whole, as one under way at the bound is cut short. Each
// head it takes up leaves expired, the heads whose record checkExpired found gone, so what is left
// there once the pass's last takeUp returns is the heads it did not reach.
//
// A hold on one of an installation's windows (githubapp.WindowScope) that stops a head ends no
// pass: the installation goes into windowHeld, which the pass keeps for both its head phases, and
// takeUpHead takes up no more of its heads this pass, while the other installations' heads are
// taken up as ever. A whole read sends a head's check runs before its check suites, which GitHub
// can charge to two windows, so each further head of the installation would spend a call on the
// other window and throw it away once the held window stopped its read.
func (r *Reconciler) takeUp(ctx context.Context, writer Writer, heads []unreadHead, c *counts, until time.Time, expired map[headKey]unreadHead, windowHeld map[int64]bool) (rest []unreadHead, at *stop, where string) {
	for i, head := range heads {
		if r.cutShort(ctx, c) {
			return nil, nil, ""
		}
		if !until.IsZero() && !r.deadlineClock().Now().Before(until) {
			return heads[i:], nil, ""
		}
		c.unread++
		delete(expired, head.key())
		if at := r.takeUpHead(ctx, writer, head, c, windowHeld); at != nil {
			if installation, window := githubapp.WindowInstallation(at.scope); window {
				windowHeld[installation] = true
				r.Logger.Info(installationLeftLine, "installation", installation, "repository", head.repo, "pr", head.number, "sha", head.sha,
					"rate_limit_scope", at.scope, "rate_limit_until", at.until.UTC().Format(time.RFC3339))
				continue
			}
			return nil, at, head.repo + "#" + strconv.Itoa(head.number)
		}
	}
	return nil, nil, ""
}

// installationLeftLine is what a pass logs, at INFO, as a hold on one of an installation's windows
// stops a head and the pass leaves the installation's other heads (takeUp): the pass line reports
// a limit that ended the pass, and this one ended none.
const installationLeftLine = "ci reconcile takes up no more heads of an installation this pass: a hold on one of its windows stopped a head"

// installationHeld is whether owner/name's installation is in windowHeld: a hold on one of its
// windows stopped a head of this pass (takeUp). The installation is read by its ID, as the client
// resolves a repository to mint its token (githubapp.Client.RepositoryInstallation), never by the
// owner's name, and with no mint. A lookup GitHub refused with a rate limit answers that limit's
// stop, as the head's token call would have (takeUpHead): a limit on the App's budget ends the
// pass. Any other failed lookup while windowHeld holds an installation answers true: the head may
// be of that installation, and its token call would look it up again and, where that lookup
// succeeds, send a call on the installation's other window. The head is left for the next pass,
// which takes it up as ever.
func (r *Reconciler) installationHeld(ctx context.Context, owner, name string, windowHeld map[int64]bool) (bool, *stop) {
	if len(windowHeld) == 0 {
		return false, nil
	}
	installation, err := r.GitHub.RepositoryInstallation(ctx, owner, name)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		return true, at
	}
	return err != nil || windowHeld[installation], nil
}

// takeUpHead takes up one head: it stamps a head whose records carry it on by itself, and reads
// and records one whose records do not, or that has none (Pass), each by the listener the pass
// runs beside as it began (carriesHead). A head the start order marked (unreadHead.readCarried) is
// read and recorded as one whose record does not carry it, whatever its record says, and then
// stamped or left by the record after the read, as every head read is. A read whose writes all
// landed and repaired the head's record is named at INFO (noteRepair). A head whose records still
// carry nothing after its read is stamped from the read's answer where that answer shows later CI
// reaching the head without a read of the pass, named at INFO, beside a listener that marks
// records: every run and suite GitHub answered names the head's pull request in the repository
// read (headAnswer.namesPull), or GitHub answered nothing (headAnswer.empty), and the record under
// the writes' key, read from the bucket's leader, waits on no end and holds no verify stop
// (stampAnswered). Any other such head is left unread to read again, a stamped one among
// them (leaveUnread): after a wait, named at INFO, beside a listener that marks records, and in
// the round, named by no line of its own, beside the older listener, where such heads are some
// hundreds a pass. A refused verify-stop clear instead leaves the head with no wait, so the next
// pass reads it again. It answers the rate limit that ended the pass at this head, which leaves the
// head as it was, and nil for every other outcome. A head of an installation in windowHeld, whose
// heads a hold on one of its windows stopped this pass (takeUp), is stamped where its records
// carry it, which asks GitHub nothing, and else left with no read, no failure and no wait of its
// own: the hold did not meet the head, and the next pass takes it up as ever. A head a limit holds
// that another read of it met (heldHeads), the verify loop's or this pass's own whose end came and
// whose row another process moved on, is left unstamped and waited on, with no read. Where the
// client's cache knows the repository's installation, that installation's own row is read before
// the token is asked for, and a hold it finds is remembered on the head.
//
// The head is read from GitHub, and what GitHub answered written, only while it is still the head
// of its open pull request by the row that wins across the case spellings of its repository
// (stillCurrent): checked right before the first request, so a head a push moved after the pass
// listed it costs GitHub nothing, and again under the lock of the pull request's head before the
// write (writeUnderHeadLock), so a push that moves it while GitHub answers leaves its record as it
// was. Every way out that writes the head no record and does not give it up checks whether the
// bucket holds a record of it at all, and marks the issues that hold the pull request where it
// does not (leftUnstamped). A head this process gave up whose stamp and mark did not commit
// (givenUp) is given up again at once, with no read of GitHub.
//
// A stopped carriage is retained from before the whole read. Only a fresh named-pull read after
// that whole read can clear that exact stop (reactivateHead); the stored open row is candidacy,
// not currentness evidence.
func (r *Reconciler) takeUpHead(ctx context.Context, writer Writer, head unreadHead, c *counts, windowHeld map[int64]bool) *stop {
	if _, held := r.givenUp[head.key()]; held {
		c.gaveUp++
		r.giveUp(ctx, writer, head)
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
	if err != nil {
		// A name GitHub does not allow can name no record and no repository a read reaches.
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
		if until, deferred := r.deferredRollups[head.key()]; deferred {
			// A start read's rollup of the head is still to be asked (dueRollups), which decides
			// whether its record is repaired or stamped: the head is left unread, so the pass
			// beside a listener that marks records, which takes up unread heads alone, takes it
			// up again, and it waits until the rollup is due (headDeferred).
			r.headDeferred(head, until)
			r.leftUnstamped(ctx, writer, head)
			return nil
		}
		c.recorded++
		r.stampRead(ctx, writer, head, c.marks, first.Created)
		return nil
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		r.leftUnstamped(ctx, writer, head)
		return at
	}
	if held, at := r.installationHeld(ctx, owner, name, windowHeld); held {
		r.leftUnstamped(ctx, writer, head)
		return at
	}
	if at := r.heldStop(ctx, head.heldKey()); at != nil {
		// A limit another read of the head met holds it, the verify loop's or this pass's own,
		// whose end another process's answer moved on (heldStop): the head is waited on, as one
		// this pass's read was stopped at, and the pass goes on.
		r.leftUnstamped(ctx, writer, head)
		r.headHeld(head, at)
		return nil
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
	// The installation's own row is checked before the token call where the shared cache knows
	// the repository's installation: a mint or a renewal is an App call that row's hold makes in
	// vain. The App's row was read above, and is read again with the installation's after the token
	// call, for an installation the cache does not know yet and a row recorded meanwhile. Either
	// stop is remembered on the head (headHeld), so the pass does not take the head up again before
	// the limit ends.
	if installation, known := r.GitHub.KnownRepositoryInstallation(owner, name); known {
		if at := r.limited(ctx, githubapp.InstallationScope(installation)); at != nil {
			r.leftUnstamped(ctx, writer, head)
			r.headHeld(head, at)
			return at
		}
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
		r.headHeld(head, at)
		return at
	}
	pull := pullHead{token: token, scope: scope, owner: owner, repo: name, number: number, sha: head.sha, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			r.leftUnstamped(ctx, writer, head)
			r.headHeld(head, at)
			return at
		}
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	// The record is keyed by the name GitHub gave the repository in its answer, the name the
	// listener's webhook records are keyed by, which the row may spell in another case.
	if gitHubOwner, gitHubName, ok := r.learnGitHubName(head.repo, answer.suites); ok {
		pull.owner, pull.repo = gitHubOwner, gitHubName
	}
	// before is the record the read's writes are judged against (noteRepair): the record under the
	// key the writes go to, GitHub's name for the repository, as the bucket held it before them
	// (cistore's ReadHead). It is read here, before the writes, under that key alone: the look that
	// took the head up (carriesHead) reads every spelling of the repository's name and answers no
	// one key's record, and GitHub may spell the repository otherwise than the head was looked up
	// under, as it does a row its writer keyed lower-cased (unreadHead) until a read teaches the
	// pass GitHub's name. A read that fails leaves the writes unjudged, and they name no repair.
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
		// A write that a later read might make land did not: the pass stamps nothing, and a pass
		// after the wait, finding no record or one without what GitHub holds, reads it again.
		c.failed++
		r.headFailed(head, r.clock())
		r.leftUnstamped(ctx, writer, head)
		return nil
	}
	// A start read's repair of the head is done once one whole read of it landed.
	delete(r.carriedRepairs, head.key())
	var clearRefused bool
	if first.Stopped {
		// The stop is cleared under the key it was read under, which pull's may no longer be.
		stopped := contracts.CIHead{Owner: owner, Repo: name, Number: number, SHA: head.sha}
		var at *stop
		if clearRefused, at = r.reactivateHead(ctx, writer, stopped, first, pull, c); at != nil {
			r.headHeld(head, at)
			return at
		}
		if r.cutShort(ctx, c) {
			return nil
		}
	}
	// The head is stamped once its records carry it on by itself (cistore's CarriesHead), which
	// the bucket decides and keeps across a restart.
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
	// after is the record under the writes' key once they landed, read for the repair line and,
	// where the answer could stamp the head, for the stamp's last checks: the record waits on no end
	// and holds no verify stop. That read goes to the stream's leader (ReadHeadFromLeader), as the
	// look before it (CarriesHead) does: a copy of the bucket can answer a direct get up to one
	// write behind the leader, the record as it was before this pass's writes or with no stop that
	// has landed since, which would stamp a head whose runs still run.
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
	// Otherwise the head is left unread for the pass to read again (waits.go), and a stamp a pass
	// wrote before, at a read whose records carried the head, is cleared: nothing else reads such a
	// head again beside a listener that marks records.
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

// dueHeadsQuery reads at most $1 open heads whose record is due to have left the CI bucket, which
// pull_request_heads_ci_expiry (migration 20261210230405) holds: a row whose deadline
// (ci_record_expires_at) has passed, or one stamped at its head with no deadline, as a pass stamped
// a head before rows kept one. A row whose deadline has not passed is never read, so a record the
// listener keeps writing is never looked at however often it writes it, and a head given up for
// good (ci_gave_up_sha) never comes back. The row that wins across the case spellings of its pull
// request's repository is the one read (authoritativeRow), the deadline longest passed first.
const dueHeadsQuery = `
	select h.repo, h.number, h.head_sha, h.ci_read_sha is not distinct from h.head_sha, h.ci_record_expires_at
	from pull_request_heads h
	where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
	  and (h.ci_record_expires_at is not null or h.ci_read_sha = h.head_sha)
	  and (h.ci_record_expires_at <= now() or (h.ci_read_sha = h.head_sha and h.ci_record_expires_at is null))
	  and ` + authoritativeRow + `
	order by h.ci_record_expires_at nulls first, h.repo, h.number
	limit $1`

// dueHeads reads at most limit heads whose record is due to have left the bucket (dueHeadsQuery).
// A head's expiresAt is the deadline that passed, and null for a stamp kept with none.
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

// checkExpired checks the heads whose record is due to have left the CI bucket (dueHeads), at most
// UnreadPerPass of them, before the pass takes up any head, and answers those whose record is gone
// for the pass to read from GitHub (reading). It asks the bucket of each (probeRecord): a stamped
// head whether its records still carry it (CarriesHead), records that no longer do counting as
// gone, and any other head, or every head of a pass that reads nothing (not reading), whether it
// holds a record of it at all (HasRecord).
//
//   - A record still there moves the deadline on to its expiry, and at least Interval on (advance),
//     with no mark: a record a webhook wrote again lives on, and its settlement is the listener's.
//   - A probe that fails moves the deadline Interval on, so the head is probed again at a later
//     pass, and where the deadline had passed -- not on the first probe of a stamp kept with none
//     -- marks the issues that hold its pull request (markHead), so the check states settler
//     withdraws a state it computed from a record it cannot read.
//   - A record that is gone, on a pass that reads, clears the head's stamp and keeps its deadline,
//     setting one where the row held none (leaveExpired), with no mark: the head is then unread,
//     and the pass reads it from GitHub like any unread head, its wait forgotten unless a rate
//     limit still holds it (headWait.held), when the pass reads it once the limit ends and marks
//     its issues meanwhile, and the record that read writes marks the issues through the record's
//     own writes. Until a record lands or a mark is made the deadline stays passed, so a pass that
//     ends, or a process that dies, between the two leaves the head for the next pass to find,
//     under a limit as well.
//   - A record that is gone, on a pass that reads nothing, marks the issues that hold its pull
//     request where the head is still current (markHead), and once the mark is made clears the
//     head's stamp and deadline (clearExpiry), so a pass after it marks nothing more.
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
				// A wait a rate limit still holds is kept: the pass reads the head when the limit
				// ends, and until then marks the issues that hold it, as for any expired head it
				// does not reach (Pass).
				if !r.headWaits[head.key()].held(r.clock()) {
					delete(r.headWaits, head.key())
				}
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

// probeRecord asks the bucket whether it still holds head's record (checkExpired): with reading,
// a stamped head's whether its records still carry it (CarriesHead's effective answer), with when
// its newest carrying key under the repository's case spellings was put; otherwise whether it
// holds any record of the head (HasRecord), with when its newest key was put. A repository name
// that can name no record holds none.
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

// recordName is the owner and name head's record is keyed by: the name GitHub gives the row's
// repository (githubName). The bucket is read under every spelling of it that differs in case
// alone (cistore's headKeys). ok is false for a name GitHub does not allow, which names no record.
func (r *Reconciler) recordName(head unreadHead) (owner, name string, ok bool) {
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
	return owner, name, err == nil
}

// advanceExpiry moves the deadline of head's row to expires, and at least Interval on from now,
// and never back: a deadline checkExpired found passed whose record is still there, or whose
// bucket it could not read, which a later pass checks again. A write that fails is logged.
func (r *Reconciler) advanceExpiry(ctx context.Context, head unreadHead, expires pgtype.Timestamptz) {
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads
		set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz, now() + make_interval(secs => $5::float8))
		where repo = $1 and number = $2 and head_sha = $3
	`, head.repo, head.number, head.sha, expires, Interval.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile did not move on when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// leaveExpired leaves unread a head checkExpired found the record of gone: its row's stamp is
// cleared, and its deadline kept, or set to now where the row held none, in one write made only
// where the row still holds the head and the deadline the pass read, so a record that landed again
// meanwhile, whose writer moved the deadline on, leaves the row as it is. The deadline is never
// cleared here, so the head stays one checkExpired finds until a read lands a record or a mark is
// made (leftUnstamped). It answers the head as left, with the deadline the row now holds, and
// false where no row was written; a write that fails is logged.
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

// markDueWithoutBucket is checkExpired for a pass that could not bind the CI record writer, read
// from Postgres alone: each open head whose deadline has passed (at most UnreadPerPass, the
// deadline longest passed first), never one whose deadline has not and never a stamp kept with
// none, has its deadline moved Interval on and the issues that hold its pull request marked, in
// one statement, so the check states settler withdraws a state it computed from a record it cannot
// read while the bucket stays down, and marks it again each Interval until it can.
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

// reactivateHead clears only the stop read before the whole head read, in that same stream.
// ClearVerifyStop guards its revision, generation and all three stop fields, and changes only
// those three. After conclusive, current named-pull evidence, it reports a refused clear for a
// guard refusal, including a changed stream. A head whose record still carries nothing then
// waits for no unrecorded retry, and the next pass reads it again. Any other clear error keeps
// the existing wait.
// No clear answers a verify request: the listener must claim, ask and pass ClaimStillHeld again.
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

// readMarks reads the webhook marks of the records the CI bucket changed since this process's last
// read of them that succeeded (cistore's ReadMarks), or, at its first and wherever that read began
// more than MarkWindow ago, of every record written in the last MarkWindow, and moves markedAt to
// the newest of them, at most now: the mark's time is the listener's clock, which may run ahead of
// the pass's. A mark is the time a listener's webhook wrote it, which no read or write of
// Dispatch's moves (cistore's State.WebhookAt), so the pass tells the listener it runs beside from
// what the bucket holds rather than from the heads this process has read: a new process beside a
// listener that marked a record in the last MarkWindow begins beside it, and a mark a rolled-back
// listener left in the bucket keeps the pass beside a listener that marks records for MarkWindow
// after that listener's last webhook write and no longer, however often Dispatch writes the record.
//
// A read that fails is named at WARN and moves neither markedAt nor the cursor: the pass goes on
// with what the reads before it found, so it still takes up the heads, and the next pass reads
// again from where the last read that succeeded ended. Which heads a pass takes up then is
// knowsTheLastHour's to say.
//
// It answers what the read answered (cistore's Marks), and the zero Marks for a read that failed.
// A read that read every record's key, which a process's first read does, answers the spellings of
// the repositories those keys name (Marks.Whole, Marks.Spellings), which the start read keys its
// reads by (readStart).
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

// carriesHead asks the CI bucket whether head's records, keyed by owner, repo and number, carry
// the head on by itself (cistore's CarriesHead: under every spelling of the repository's name
// that differs in case alone), and answers that carriage, with the stop and stream it read under
// the asked key and Created, when the newest record that carries it was put, from which the row's
// deadline is kept (stampRead), whether it carries the head, and ok.
//
// Beside a listener that marks records (counts.marks), the head is carried as cistore's effective
// answer decides. Beside one that writes no mark, only an overflowed record carries it, which no
// read mends: that listener asks Dispatch for no read of a head it holds, so a marked record it
// left in place carries nothing, and the pass reads the head as the listing pass read every open
// head.
// A read that fails is counted failed, read again after the verify loop's wait and named at
// WARN, and answers ok false.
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

// noteRepair names at INFO a head whose read repaired its CI record: the read's writes, all of
// which landed and one of which changed the record, made a record where the bucket held none
// before them, or moved the record's snapshot (cistore's HeadRecord.Snapshot), which is what the
// listener settles on. A write that changed only what the snapshot leaves out, an App id restored
// among it, repaired nothing and names nothing. before and after are the record as the bucket held
// it under the writes' key before them and after them; the snapshots are taken only here, so a
// read that changed nothing costs no hash. docs/site/src/content/docs/dispatch/server/ci-reconcile.md
// gives operators the line, which names the head as its row does, as the start read's line does
// (readStart).
func (r *Reconciler) noteRepair(head unreadHead, before, after headRecord) {
	if !after.Found || (before.Found && before.Snapshot() == after.Snapshot()) {
		return
	}
	r.Logger.Info("ci reconcile repaired a head's CI record", "repository", head.repo, "pr", head.number, "sha", head.sha)
}

// githubName is the name GitHub gives the repository a row names, as a head's read last answered
// it (learnGitHubName), and the row's own name before any read has.
func (r *Reconciler) githubName(row string) string {
	if known, ok := r.githubNames[row]; ok {
		return known
	}
	return row
}

// learnGitHubName takes the name GitHub gives a row's repository from the check suites of a
// head's read -- each carries its repository's full_name, in GitHub's case -- remembers it for
// the row's later heads, and answers it split into owner and name. A read that answered no suite
// names nothing, and the row's own name stands.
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

// cutShort reports whether the pass's time is up: its own bound (PassTimeout, or a test's
// PassDeadline) has passed, or the caller whose loop runs it cancelled it. The pass ends where it
// stands on either, and logs the one line every pass logs. It is also what tells a failed read that
// is the pass's own ending from one that is the head's own fault: a request the ending killed is
// named at no WARN, and the head is left as it was.
func (r *Reconciler) cutShort(ctx context.Context, c *counts) bool {
	if ctx.Err() == nil {
		return false
	}
	// Only the pass's own bound is the deadline the line reports: a cancelled caller is the
	// process going down, which is not a pass that ran out of its interval.
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}
