package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type unreadHead struct {
	repo        string
	number      int
	sha         string
	headVersion pgtype.Int8
	stamped     bool
	expiresAt   pgtype.Timestamptz
	readCarried bool
	wholeAsked  bool
	wholeAsks   int64
	scoped      []scopedRead
	expired     bool
	via         string
	recordRepo  string
	// readVia is the row's read_via, whether or not a whole read goes through it: main kept one
	// row, and one wait, for a pull request read through the fork, so every read of the row that
	// lists its own repository or read_via keeps the wait of its own repository (waitKey).
	readVia string
	// ownRead is whether the pass listed the row for its own read, where main listed the row it is
	// keyed as (headsQuery); a row listed only for a due scoped read of another repository is not.
	ownRead bool
	// scopedKey, on a head taken up for one scoped read (takeUpHead), is that read's key, the
	// repository its wait is keyed by (waitKey).
	scopedKey string
	capped    bool
	overdue   time.Duration
	closed    bool
}

// scopedRead is one unanswered scoped whole read of a row: its key (the lowercased repository),
// the repository as the row spells it (ScopedCIReadRepo), and its own count of requests.
type scopedRead struct {
	key, repo string
	asks      int64
}

// whole reports whether h carries a whole read: its own (ci_read_whole_sha) or a scoped one.
func (h unreadHead) whole() bool { return h.wholeAsked || len(h.scoped) > 0 }

// splitScoped splits h's scoped reads into those its own read answers, which name the repository
// that read lists (read_via, else its ordinary CI record repository), and the others, each read on
// its own in the same pass, as main read each of the rows this row stands for.
func (h unreadHead) splitScoped() (own, others []scopedRead) {
	repo := h.via
	if repo == "" {
		repo = h.ordinaryRecordRepo()
	}
	for _, read := range h.scoped {
		if strings.EqualFold(read.repo, repo) || read.key == strings.ToLower(repo) {
			own = append(own, read)
		} else {
			others = append(others, read)
		}
	}
	return own, others
}

const ciReadLeftForLater = "0"

const leftForLater = `(h.ci_read_sha is not distinct from h.head_sha and h.ci_read_version is not distinct from ` + ciReadLeftForLater + `)`

const (
	currentCIStamp = `(h.ci_read_sha is not distinct from h.head_sha
		and h.ci_read_version is not distinct from h.ci_head_version
		and coalesce(h.ci_read_version, ` + ciReadLeftForLater + `) > ` + ciReadLeftForLater + `)`
	// wholeReadVia is a whole read through read_via standing at the head: the row's own
	// (ci_read_whole_sha), as main asked it, or a scoped read of read_via, as the settle asks it of
	// a row keyed under another repository than its commit's. Main read that whole read first, as
	// the row's own read, under the row's one wait; so does the pass.
	wholeReadVia = `(h.read_via is not null and (h.ci_read_whole_sha = h.head_sha or coalesce(
		h.ci_read_whole_scoped->lower(h.read_via)->>'sha' = h.head_sha
		and h.ci_read_whole_scoped->lower(h.read_via)->>'done' is distinct from 'true', false)))`
	// ownReadRepo is the repository the row's own read lists, lowercased: read_via for a whole read
	// through it, else its ordinary CI record repository (unreadHead.splitScoped, waitKey).
	ownReadRepo = `lower(coalesce(nullif(case when ` + wholeReadVia + ` then h.read_via end, ''), nullif(` +
		delivery.CIOrdinaryRecordRepo + `, ''), h.repo))`
	ownScopedCIEntry = `(e.key = ` + ownReadRepo + `)`
	// A wait holds a read of one repository of a row where $2-$4 name the row's repo and that
	// repository joined by '|' (waitKey), which no repository name holds: the row's own read by the
	// repository it lists, a scoped read by its key. So a read of one repository keeps one wait
	// whether it is taken up as the row's own read or as a scoped read, as main held each row apart.
	// A row read through read_via was one row on main, with one wait: each of its reads that lists
	// its own repository or read_via keeps the wait of its own repository (ownWaitRepo,
	// scopedWaitRepo). Example: the parent's own read fails, then a whole read through the fork is
	// asked; the fork's read waits for the parent's retry, and a failure of it counts on from the
	// parent's, as main's one wait did.
	ownWaitRepo    = `(case when coalesce(h.read_via, '') <> '' then lower(h.repo) else ` + ownReadRepo + ` end)`
	scopedWaitRepo = `(case when coalesce(h.read_via, '') <> '' and e.key = lower(h.read_via) then lower(h.repo) else e.key end)`
	ownReadWaits   = `exists (select 1 from unnest($2::text[], $3::bigint[], $4::text[]) as w(repo, number, sha)
		where w.repo = h.repo || '|' || ` + ownWaitRepo + ` and w.number = h.number and w.sha = h.head_sha)`
	scopedReadWaits = `exists (select 1 from unnest($2::text[], $3::bigint[], $4::text[]) as w(repo, number, sha)
		where w.repo = h.repo || '|' || ` + scopedWaitRepo + ` and w.number = h.number and w.sha = h.head_sha)`
	// A listed scoped read is one the row's own read answers, or one of another repository whose
	// wait has ended and that the row's CI repair still covers (delivery.ScopedCIEntryInScope); a
	// due one is the latter alone. A scoped read of read_via left when read_via cleared is read no
	// more, as main's whole read then listed the row's own repository.
	listedScopedCIEntry   = `(` + delivery.PendingScopedCIEntry + ` and (` + ownScopedCIEntry + ` or (` + delivery.ScopedCIEntryInScope + ` and not ` + scopedReadWaits + `)))`
	dueOtherScopedCIEntry = `(` + delivery.PendingScopedCIEntry + ` and not ` + ownScopedCIEntry + ` and ` + delivery.ScopedCIEntryInScope + ` and not ` + scopedReadWaits + `)`
	otherScopedReadDue    = `exists (select 1 from ` + delivery.ScopedCIReadEntries + ` where ` + dueOtherScopedCIEntry + `)`
	ownScopedReadPending  = `exists (select 1 from ` + delivery.ScopedCIReadEntries + ` where ` + delivery.PendingScopedCIEntry + ` and ` + ownScopedCIEntry + `)`
	// The pass reads a row's own read where main read the row it is keyed as: an open head out of
	// its wait, not given up unless it is read through read_via; in a pass over unread heads, also
	// unstamped or with its own whole read or a scoped read of its own repository standing.
	ownReadOpen = `(not ` + ownReadWaits + ` and (h.ci_gave_up_sha is distinct from h.head_sha or ` + wholeReadVia + `))`
	ownReadOwed = `(` + ownReadOpen + ` and (not ` + currentCIStamp + `
		or h.ci_read_whole_sha is not distinct from h.head_sha or ` + ownScopedReadPending + `))`
	headsOpen = `
	where h.state = 'open' and h.head_sha <> ''` + headsGrace
	// headsOpenOrLeft is headsOpen with the rows of closed pull requests whose expired head a pass
	// left for a later pass (leftForLater), which the expired list reads (expiredHeads).
	headsOpenOrLeft = `
	where (h.state = 'open' or ` + leftForLater + `) and h.head_sha <> ''` + headsGrace
	headsGrace = `
	  and (h.event_at is null or h.event_at <= now() - make_interval(secs => $1))`
	headsQueryOrder = `
	order by r.read_at nulls first, h.event_at desc nulls last, h.repo, h.number
	limit $5`
	expiredOrder = `
	order by h.ci_record_expires_at, h.repo, h.number
	limit $5`

	owedHeads = `
	from pull_request_heads h` + headsOpen + `
	  and (` + ownReadOwed + ` or ` + otherScopedReadDue + `)`
	owedHeadsQuery = `
	select now(), (select min(h.event_at)` + owedHeads + `),
	  (select count(*)` + owedHeads + ` and h.event_at is null)`
)

var (
	unreadHeadsQuery = headsQuery(headsOpen, `(`+ownReadOwed+` and not `+expiryRead+`)`, true, headsQueryOrder)
	openHeadsQuery   = headsQuery(headsOpen, `(`+ownReadOpen+` and not `+expiryRead+`)`, true, headsQueryOrder)
	// The expired list lists the own reads whose record expired, which the hourly cap takes up
	// (takeUpExpired); the lists above hold each due scoped read of another repository.
	expiredUnreadQuery = headsQuery(headsOpenOrLeft, `(`+ownReadOwed+` and `+expiryRead+`)`, false, expiredOrder)
	expiredOpenQuery   = headsQuery(headsOpenOrLeft, `(`+ownReadOpen+` and `+expiryRead+`)`, false, expiredOrder)
)

// headsQuery lists, in where and in order, the heads a pass takes up: each whose own read is listed
// (ownRead), and, where others, each that holds a due scoped read of another repository. It selects
// ownRead, false where it is null (a given-up row with a read_via and no whole read), then
// expiryColumns and whether the pull request is closed. A list without others (the expired lists)
// selects only the scoped reads of the row's own repository, which its own read answers: the lists
// with others take up each due scoped read of another repository, once in a pass and only while
// its pull request is open, as main read the fork's row apart from the row whose record expired.
func headsQuery(where, ownRead string, others bool, order string) string {
	listed, scoped := ownRead, `(`+delivery.PendingScopedCIEntry+` and `+ownScopedCIEntry+`)`
	if others {
		listed, scoped = `(`+ownRead+` or `+otherScopedReadDue+`)`, listedScopedCIEntry
	}
	return `
	select h.repo, h.number, h.head_sha, h.ci_head_version, ` + currentCIStamp + `, h.ci_record_expires_at,
	  h.ci_read_whole_sha is not distinct from h.head_sha, h.ci_read_whole_asks, coalesce(h.ci_record_expires_at <= now(), false),
	  ` + delivery.ScopedCIReadsWhere("e.key", "text", scoped) + `,
	  ` + delivery.ScopedCIReadsWhere(delivery.ScopedCIReadRepo("e.key"), "text", scoped) + `,
	  ` + delivery.ScopedCIReadsWhere(delivery.ScopedCIReadAsks, "bigint", scoped) + `,
	  case when ` + wholeReadVia + ` then h.read_via else '' end,
	  ` + delivery.CIOrdinaryRecordRepo + `, coalesce(h.read_via, ''), coalesce(` + ownRead + `, false), ` + expiryColumns + `, h.state <> 'open'
	from pull_request_heads h
	left join unnest($6::text[], $7::bigint[], $8::text[], $9::timestamptz[]) as r(repo, number, sha, read_at)
	  on r.repo = h.repo and r.number = h.number and r.sha = h.head_sha` + where + `
	  and ` + listed + order
}

// expiryRead is a row whose CI record expired and whose own read no whole read asks: main asked a
// whole read as the row's own (ci_read_whole_sha), which the settle asks of a row keyed under
// another repository than its commit's as a scoped read of the repository the own read lists
// (ownScopedReadPending), and an asked whole read is read without the hourly cap.
const expiryRead = `(h.ci_record_expires_at is not null and h.ci_record_expires_at <= now()
	  and h.ci_record_expires_at > ` + passedForGood + `
	  and h.ci_read_whole_sha is distinct from h.head_sha and not ` + ownScopedReadPending + `)`

const expiryColumns = expiryRead + `,
	  case when ` + expiryRead + ` then extract(epoch from now() - h.ci_record_expires_at)::float8 else 0 end`

const passedForGood = `'-infinity'::timestamptz`

const notLeftUnread = `(h.ci_read_sha = h.head_sha or h.ci_record_expires_at > ` + passedForGood + `)`

func (r *Reconciler) unreadHeads(ctx context.Context, grace time.Duration, limit int, pending pendingHeads, stamped bool) ([]unreadHead, error) {
	query := unreadHeadsQuery
	if stamped {
		query = openHeadsQuery
	}
	return r.queryHeads(ctx, query, grace, limit, pending)
}

func (r *Reconciler) expiredHeads(ctx context.Context, grace time.Duration, limit int, pending pendingHeads, stamped bool) ([]unreadHead, error) {
	query := expiredUnreadQuery
	if stamped {
		query = expiredOpenQuery
	}
	return r.queryHeads(ctx, query, grace, limit, pending)
}

func (r *Reconciler) queryHeads(ctx context.Context, query string, grace time.Duration, limit int, pending pendingHeads) ([]unreadHead, error) {
	rows, err := r.Pool.Query(ctx, query, grace.Seconds(),
		pending.waitRepos, pending.waitNumbers, pending.waitSHAs, limit,
		pending.readRepos, pending.readNumbers, pending.readSHAs, pending.readTimes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heads []unreadHead
	for rows.Next() {
		var head unreadHead
		var keys, repos []string
		var asks []int64
		var overdue float64
		if err := rows.Scan(&head.repo, &head.number, &head.sha, &head.headVersion, &head.stamped, &head.expiresAt,
			&head.wholeAsked, &head.wholeAsks, &head.expired, &keys, &repos, &asks, &head.via, &head.recordRepo, &head.readVia, &head.ownRead,
			&head.capped, &overdue, &head.closed); err != nil {
			return nil, err
		}
		if len(keys) != len(repos) || len(keys) != len(asks) {
			return nil, fmt.Errorf("the scoped whole reads of %s#%d came back as %d keys, %d repositories and %d counts", head.repo, head.number, len(keys), len(repos), len(asks))
		}
		for i := range keys {
			head.scoped = append(head.scoped, scopedRead{key: keys[i], repo: repos[i], asks: asks[i]})
		}
		head.overdue = time.Duration(overdue * float64(time.Second))
		heads = append(heads, head)
	}
	return heads, rows.Err()
}

type owedRead struct {
	readAt  time.Time
	oldest  *time.Time
	undated int
}

func (r *Reconciler) readOwed(ctx context.Context, grace time.Duration, pending pendingHeads, c *counts) {
	var owed owedRead
	if err := r.Pool.QueryRow(ctx, owedHeadsQuery, grace.Seconds(), pending.waitRepos, pending.waitNumbers, pending.waitSHAs).
		Scan(&owed.readAt, &owed.oldest, &owed.undated); err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no oldest owed head", "error", err)
		}
		return
	}
	c.owed = &owed
}

const keptExpiry = `case when not $5::boolean and ci_record_expires_at <= now() then ci_record_expires_at
	  else greatest(ci_record_expires_at, $4::timestamptz) end`

func (r *Reconciler) stampRead(ctx context.Context, writer Writer, head unreadHead, marks bool, created time.Time, landed bool) {
	if marks {
		delete(r.headWaits, head.waitKey())
	} else {
		r.headStamped(head, r.clock())
	}
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads h
		set ci_read_sha = $3,
		    ci_head_version = coalesce(nullif(ci_head_version, 0), 1),
		    ci_read_version = coalesce(nullif(ci_head_version, 0), 1),
		    ci_record_expires_at = `+keptExpiry+`
		where repo = $1 and number = $2 and head_sha = $3
		  and (state = 'open' or $7::boolean) and ci_head_version is not distinct from $6::bigint
		  and (not `+currentCIStamp+` or ci_record_expires_at is distinct from `+keptExpiry+`)
	`, head.repo, head.number, head.sha, r.recordExpiry(writer, created), landed, head.headVersion, head.closed); err != nil {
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
		    ci_head_version = coalesce(nullif(ci_head_version, 0), 1),
		    ci_read_version = coalesce(nullif(ci_head_version, 0), 1),
		    ci_record_expires_at = greatest(ci_record_expires_at,
		      coalesce($4::timestamptz, now() + make_interval(secs => $5::float8)))
		where repo = $1 and number = $2 and head_sha = $3
		  and state = 'open' and ci_head_version is not distinct from $6::bigint
		returning ci_record_expires_at
	`, head.repo, head.number, head.sha, deadline, age.Seconds(), head.headVersion).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Timestamptz{}, false
	}
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci reconcile did not stamp a head its read answered", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
		return pgtype.Timestamptz{}, false
	}
	delete(r.headWaits, head.waitKey())
	return expires, true
}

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
	delete(r.headWaits, head.waitKey())
	exists := false
	if owner, name, ok := r.recordName(head); ok {
		var err error
		if exists, _, err = writer.HasRecord(ctx, owner, name, strconv.Itoa(head.number), head.sha); err != nil {
			exists = true
			r.Logger.Warn("ci reconcile did not read whether the CI bucket holds a record of a head it gave up",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
	}
	if r.stampGivenUp(ctx, head) && !exists {
		r.clearExpiry(ctx, head, false)
	}
}

func (r *Reconciler) stampGivenUp(ctx context.Context, head unreadHead) bool {
	failed := func(err error) bool {
		r.Logger.Warn("ci reconcile did not stamp a head it gave up", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return false
	}
	tx, err := duty.BeginFenced(ctx, r.Pool, pgx.TxOptions{})
	if err != nil {
		return failed(err)
	}
	defer func() { _ = rollbackOnItsOwnContext(ctx, tx) }()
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

func (r *Reconciler) leaveForLater(ctx context.Context, writer Writer, head unreadHead) {
	if ctx.Err() != nil {
		return
	}
	exists, _, err := r.probeRecord(ctx, writer, head, false)
	if err != nil {
		r.Logger.Warn("ci reconcile did not read whether the CI bucket holds a record of an expired head it left for a later pass",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return
	}
	if !exists && !r.markHead(ctx, r.Pool, head) {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveUnreadTimeout)
	defer cancel()
	if _, err := r.Pool.Exec(write, `
		update pull_request_heads set ci_read_sha = head_sha, ci_read_version = `+ciReadLeftForLater+`
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz
		  and ci_head_version is not distinct from $5::bigint
	`, head.repo, head.number, head.sha, head.expiresAt, head.headVersion); err != nil {
		r.Logger.Warn("ci reconcile did not leave an expired head for a later pass", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) clearExpiry(ctx context.Context, head unreadHead, unstamp bool) {
	r.hooks.runBeforeClear(head)
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_record_expires_at = case when $5::boolean and ci_record_expires_at <= now() then `+passedForGood+` end,
		  ci_read_sha = case when $5::boolean then null else ci_read_sha end
		where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz
	`, head.repo, head.number, head.sha, head.expiresAt, unstamp); err != nil {
		r.Logger.Warn("ci reconcile did not clear when a head's CI record expires", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

const markHeadQuery = `
	select check_states_owe_ci_pull_request($1, $2)
	from pull_request_heads w
	where lower(w.repo) = lower($1) and w.number = $2
	  and w.state = 'open' and ($3::text = '' or w.head_sha = $3::text)`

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
	repo        string
	state       string
	sha         string
	eventAt     *time.Time
	headVersion pgtype.Int8
	former      bool
}

func (row winningRow) sameHeadVersion(other winningRow) bool {
	return row.repo == other.repo && row.state == other.state && row.sha == other.sha &&
		row.former == other.former && row.headVersion == other.headVersion
}

const authoritativeHeadQuery = `
	select w.repo, w.state, coalesce(w.head_sha, ''), w.event_at, w.ci_head_version,
	  w.state = 'open' and exists (select 1 from pull_request_former_heads f
	          where lower(f.repo) = lower($1) and f.number = $2 and f.head_sha = $3)
	from pull_request_heads w
	where lower(w.repo) = lower($1) and w.number = $2`

func authoritativeHead(ctx context.Context, q rowQuerier, repo string, number int, sha string) (winningRow, bool, error) {
	var row winningRow
	err := q.QueryRow(ctx, authoritativeHeadQuery, repo, number, sha).Scan(&row.repo, &row.state, &row.sha, &row.eventAt, &row.headVersion, &row.former)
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
	return row.repo == head.repo && (row.state == "open" || head.closed) && row.sha == head.sha, nil
}

// headWriteTimeout is the longest that one head's records are written under its lock. The next pass writes what is left.
const headWriteTimeout = time.Minute

const headCheckTimeout = 10 * time.Second

func (r *Reconciler) writeUnderHeadLock(ctx context.Context, repo string, number int, sha string, check func(context.Context, pgx.Tx) (bool, error), write func(context.Context)) (wrote bool, err error) {
	limit := cmp.Or(r.headWriteLimit, headWriteTimeout)
	err = r.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "ci-head-records", Subject: store.PullRequestHeadLockArg(repo, number), Hold: headCheckTimeout + limit,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return delivery.LockPullRequestHead(ctx, tx, repo, number)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			defer func() { _ = rollbackOnItsOwnContext(ctx, tx) }()
			if err := store.AllowIdle(ctx, tx, limit); err != nil {
				return err
			}
			checking, stop := context.WithTimeout(ctx, headCheckTimeout)
			current, err := check(checking, tx)
			stop()
			if err != nil || !current {
				return err
			}
			r.hooks.runAfterHeadLocked(repo, number, sha)
			_ = store.Within(ctx, r.Logger, limit, "the records of a pull request's head", func(ctx context.Context) error {
				write(ctx)
				return ctx.Err()
			})
			if err := rollbackOnItsOwnContext(ctx, tx); err != nil {
				return fmt.Errorf("keep the lock of the pull request's head until the write ended: %w", err)
			}
			wrote = true
			return nil
		},
	})
	return wrote, err
}

const headLockRelease = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) error {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), headLockRelease)
	defer cancel()
	return tx.Rollback(rollback)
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

const leaveUnreadTimeout = 2 * time.Second

func (r *Reconciler) leaveUnread(ctx context.Context, head unreadHead) {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveUnreadTimeout)
	defer cancel()
	if _, err := r.Pool.Exec(write, `
		update pull_request_heads set ci_read_sha = null, ci_read_version = null
		where repo = $1 and number = $2 and head_sha = $3 and ci_read_sha = $3
		  and ci_head_version is not distinct from $4::bigint
	`, head.repo, head.number, head.sha, head.headVersion); err != nil {
		r.Logger.Warn("ci reconcile did not leave unread a head it stamped", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) endClosedWait(ctx context.Context, head unreadHead) {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveUnreadTimeout)
	defer cancel()
	if _, err := r.Pool.Exec(write, `
		update pull_request_heads set ci_read_sha = null, ci_read_version = null
		where repo = $1 and number = $2 and head_sha = $3 and state <> 'open'
		  and ci_read_sha = $3 and ci_read_version = `+ciReadLeftForLater+`
		  and ci_head_version is not distinct from $4::bigint
	`, head.repo, head.number, head.sha, head.headVersion); err != nil {
		r.Logger.Warn("ci reconcile did not end the wait of a head whose pull request closed", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func (r *Reconciler) answerWholeRead(ctx context.Context, head unreadHead) error {
	return duty.WriteFenced(ctx, r.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := finishWholeRead(ctx, tx, head); err != nil {
			return err
		}
		return r.markPullRequest(ctx, tx, head.repo, head.number, head.sha)
	})
}

func (r *Reconciler) clearWholeRead(ctx context.Context, head unreadHead) {
	if err := duty.WriteFenced(ctx, r.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return finishWholeRead(ctx, tx, head)
	}); err != nil {
		r.Logger.Warn("ci reconcile did not clear the whole-read request of a head it read whole", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

func finishWholeRead(ctx context.Context, tx pgx.Tx, head unreadHead) error {
	if head.wholeAsked {
		if err := delivery.ClearCIWholeRead(ctx, tx, head.repo, head.number, head.sha, head.wholeAsks); err != nil {
			return err
		}
	}
	for _, read := range head.scoped {
		if err := delivery.AnswerScopedCIWholeRead(ctx, tx, head.repo, head.number, head.sha, read.key, read.asks); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) Pass(ctx context.Context) {
	started := time.Now()
	c := counts{paced: true, marks: r.besideMarks(r.clock())}
	r.recordAge = recordAge{}
	r.serve(r.clock())
	caller := ctx
	ctx, attempt := githubreads.Begin(store.WithBackgroundPass(ctx), githubreads.CIReconcile)
	defer githubreads.Finish(caller, attempt, r.GitHubReads, r.Logger)
	if r.PassTimeout > 0 || !r.PassDeadline.IsZero() {
		bounded, done := r.PassDeadline.WithTimeout(r.deadlineClock(), ctx, r.PassTimeout)
		defer done()
		ctx = bounded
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
	r.appCoverage.Check(ctx, r.clock(), r.Pool, r.GitHub, r.Logger, "ci reconcile")
	marks := r.readMarks(ctx, writer, &c)
	now := r.clock()
	c.marks = r.besideMarks(now)
	expired := r.checkExpired(ctx, writer, &c, true)
	r.hooks.runAfterExpiryCheck()
	heads, expiry := r.headsToTakeUp(ctx, writer, &c, !c.marks && r.knowsTheLastHour(now), marks)
	var where string
	if at, where = r.takeUp(ctx, writer, heads, &c, expired); at == nil {
		at, where = r.takeUpExpired(ctx, writer, expiry, heads, &c, expired, record)
	}
	for _, head := range expired {
		if head.capped {
			r.leaveForLater(ctx, writer, head)
			continue
		}
		r.leftUnstamped(ctx, writer, head, false)
	}
	if at != nil {
		githubreads.NoteFailure(ctx, at.ended("at "+where))
	}
	r.report(&c, at, time.Since(started))
}

func (r *Reconciler) headsToTakeUp(ctx context.Context, writer Writer, c *counts, stamped bool, marks bucketMarks) (heads, expiry []unreadHead) {
	pending := r.waitingHeads(r.clock(), c.marks)
	c.held = len(pending.waitRepos)
	r.readOwed(ctx, UnreadGrace, pending, c)
	heads, err := r.unreadHeads(ctx, UnreadGrace, r.perPass(), pending, stamped)
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no unread heads", "error", err)
		}
		return nil, nil
	}
	if !r.startRead {
		heads = r.readStart(ctx, writer, heads, c, marks)
	}
	r.hooks.runAfterHeadsListed(heads)
	if expiry, err = r.expiredHeads(ctx, UnreadGrace, expiryListed, pending, stamped); err != nil && !r.cutShort(ctx, c) {
		r.Logger.Warn("ci reconcile read no expired heads", "error", err)
	}
	return heads, expiry
}

func (r *Reconciler) takeUp(ctx context.Context, writer Writer, heads []unreadHead, c *counts, expired map[headKey]unreadHead) (at *stop, where string) {
	for _, head := range heads {
		if r.cutShort(ctx, c) {
			return nil, ""
		}
		c.unread++
		// A row listed only for a scoped read of another repository is one main did not list as
		// the row it is keyed as, so the end of the pass leaves it unstamped where its record
		// expired, as main left that row.
		if head.ownRead {
			delete(expired, head.key())
		}
		if at := r.takeUpHead(ctx, writer, head, c); at != nil {
			return at, head.repo + "#" + strconv.Itoa(head.number)
		}
	}
	return nil, ""
}

const (
	expiryCallsPerHour  = 1000
	expiryPassesPerHour = 13
	expiryShare         = expiryCallsPerHour / expiryPassesPerHour
	expiryHeadReserve   = 8
	expiryHeadCalls     = 4
	expiryBound         = 4 * time.Hour
	expiryListed        = 5000
)

const expiryPassesQuery = `
	select count(*) from ci_reconcile_passes
	where id <> $1 and coalesce(ended_at, started_at + make_interval(secs => $2)) >= now() - interval '1 hour'`

func (r *Reconciler) expiryBase(ctx context.Context, record int64) int {
	if r.Instance == nil {
		return expiryShare
	}
	if record == 0 {
		return 0
	}
	var others int
	if err := r.Pool.QueryRow(ctx, expiryPassesQuery, record, r.period().Seconds()).Scan(&others); err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci reconcile read no passes of the last hour, so it takes up no expired head but those overdue", "error", err)
		}
		return 0
	}
	if others >= expiryPassesPerHour {
		return 0
	}
	return expiryShare
}

type expiryBudget struct {
	base                       int
	share, spent, listed, read map[string]int
	raised                     map[string]bool
}

func (r *Reconciler) expiryBudget(ctx context.Context, heads []unreadHead, record int64) expiryBudget {
	budget := expiryBudget{base: r.expiryBase(ctx, record), share: map[string]int{}, spent: map[string]int{},
		listed: map[string]int{}, read: map[string]int{}, raised: map[string]bool{}}
	perPass := (expiryShare-expiryHeadReserve)/expiryHeadCalls + 1
	period := r.period()
	due := map[string]int{}
	for _, head := range heads {
		installation := r.installation(head)
		budget.listed[installation]++
		passes := expiryPassesLeft(head, period)
		due[installation] = max(due[installation], budget.listed[installation]-perPass*(passes-1))
	}
	for installation := range budget.listed {
		share := budget.base
		if raise := due[installation]*expiryHeadCalls + expiryHeadReserve - expiryHeadCalls; due[installation] > 0 && raise > share {
			share = raise
			budget.raised[installation] = true
		}
		budget.share[installation] = share
	}
	return budget
}

func expiryPassesLeft(head unreadHead, period time.Duration) int {
	return max(1, int((expiryBound-head.overdue)/period))
}

func (r *Reconciler) installation(head unreadHead) string {
	owner, _, ok := r.recordName(head)
	if !ok {
		return strings.ToLower(head.repo)
	}
	return strings.ToLower(owner)
}

func (r *Reconciler) takeUpExpired(ctx context.Context, writer Writer, listed, taken []unreadHead, c *counts, expired map[headKey]unreadHead, record int64) (at *stop, where string) {
	heads := expiryLine(listed, expired, taken)
	if len(heads) == 0 {
		return nil, ""
	}
	budget := r.expiryBudget(ctx, heads, record)
	defer r.reportExpired(budget)
	for _, head := range heads {
		if r.cutShort(ctx, c) {
			return nil, ""
		}
		if c.unread >= r.perPass() {
			break
		}
		installation := r.installation(head)
		if budget.spent[installation]+expiryHeadReserve > budget.share[installation] {
			if expiryPassesLeft(head, r.period()) > 1 {
				continue
			}
			budget.raised[installation] = true
		}
		c.unread++
		delete(expired, head.key())
		before, failed := c.restRequests, c.failed+c.gaveUp
		at := r.takeUpHead(ctx, writer, head, c)
		spent := c.restRequests - before
		if spent == 0 && c.failed+c.gaveUp > failed {
			spent = expiryHeadCalls
		}
		budget.spent[installation] += spent
		budget.read[installation]++
		if at != nil {
			return at, head.repo + "#" + strconv.Itoa(head.number)
		}
	}
	return nil, ""
}

func expiryLine(listed []unreadHead, expired map[headKey]unreadHead, taken []unreadHead) []unreadHead {
	seen := make(map[headKey]bool, len(taken)+len(listed))
	// A row taken up for scoped reads of another repository alone (not ownRead) still owes its
	// expired own read: main kept those reads on the fork's row, apart from the row whose record
	// expired. The expired lists carry no such read (headsQuery), so the line reads none twice.
	for _, head := range taken {
		if head.ownRead {
			seen[head.key()] = true
		}
	}
	var line []unreadHead
	add := func(head unreadHead) {
		if !seen[head.key()] {
			seen[head.key()] = true
			line = append(line, head)
		}
	}
	for _, head := range listed {
		add(head)
	}
	for _, head := range expired {
		if head.capped && head.stamped {
			add(head)
		}
	}
	slices.SortStableFunc(line, func(a, b unreadHead) int {
		return cmp.Or(a.expiresAt.Time.Compare(b.expiresAt.Time), cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number))
	})
	return line
}

func (r *Reconciler) reportExpired(budget expiryBudget) {
	for installation, listed := range budget.listed {
		r.Logger.Info("ci reconcile took up expired heads under the hourly cap",
			"installation", installation, "heads_due", listed, "heads_read", budget.read[installation],
			"heads_left", listed-budget.read[installation], "requests", budget.spent[installation],
			"share", budget.share[installation], "base_share", budget.base, "raised", budget.raised[installation])
	}
}

// takeUpHead reads head: its own read where the pass listed it for one (ownRead), then each due
// scoped whole read of another repository it carries, in the same pass, as main read each of the
// rows this row stands for. Each read keeps the wait of the repository it lists (waitKey): a failed
// read of one repository holds that read alone, as main held each of its rows apart. A row read
// through read_via was one row on main: its reads keep one wait, and a scoped read under the wait
// its own read kept in this pass is left for a later pass. A head with no scoped read of another
// repository is read as before (takeUpOwnHead).
func (r *Reconciler) takeUpHead(ctx context.Context, writer Writer, head unreadHead, c *counts) *stop {
	own, others := head.splitScoped()
	if len(others) == 0 {
		if !head.ownRead {
			return nil
		}
		return r.takeUpOwnHead(ctx, writer, head, c)
	}
	if head.ownRead {
		ownHead := head
		ownHead.scoped = own
		if at := r.takeUpOwnHead(ctx, writer, ownHead, c); at != nil {
			return at
		}
	}
	for _, read := range others {
		if r.cutShort(ctx, c) {
			break
		}
		via := head
		via.via, via.wholeAsked, via.scoped, via.scopedKey = read.repo, false, []scopedRead{read}, read.key
		// Main read a row read through read_via once a pass, under one wait: a scoped read that
		// keeps the wait the own read just kept waits for a later pass (waitKey).
		if head.ownRead && via.waitKey() == head.waitKey() {
			continue
		}
		if at := r.takeUpWholeReadVia(ctx, writer, via, c); at != nil {
			return at
		}
	}
	return nil
}

// takeUpOwnHead reads head in the repository its own read lists: read_via for a whole read through
// it, else its ordinary CI record repository. It answers the scoped reads head carries, which name
// that repository (splitScoped).
func (r *Reconciler) takeUpOwnHead(ctx context.Context, writer Writer, head unreadHead, c *counts) *stop {
	if head.capped {
		defer r.endClosedWait(ctx, head)
	}
	if head.via != "" {
		return r.takeUpWholeReadVia(ctx, writer, head, c)
	}
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.ordinaryRecordRepo()))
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
	if carried && !head.readCarried && !head.whole() && !head.expired {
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
	if gitHubOwner, gitHubName, ok := r.learnGitHubName(head.ordinaryRecordRepo(), answer.suites); ok {
		pull.owner, pull.repo = gitHubOwner, gitHubName
	}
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
	wrote, err := r.writeUnderHeadLock(ctx, head.repo, head.number, head.sha, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.stillCurrent(ctx, tx, head)
	}, func(ctx context.Context) {
		changed, landed = r.record(ctx, writer, pull, answer)
	})
	if err != nil {
		if !r.cutShort(ctx, c) {
			c.failed++
			retry := r.headFailed(head, r.clock())
			r.Logger.Warn("ci reconcile did not hold the lock of the pull request's head through the write of a head it read",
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
	if head.whole() && answer.workflowsUnread {
		c.failed++
		if head.stamped || head.capped {
			r.leaveUnread(ctx, head)
		}
		if clearRefused {
			r.headRetryNextPass(head)
		} else {
			r.headWorkflowFailed(head, r.clock())
		}
		r.leftUnstamped(ctx, writer, head, true)
		return nil
	}
	last, carried, ok := r.carriesHead(writer, pull.owner, pull.repo, number, head, c)
	if !ok {
		if head.stamped || head.capped {
			r.leaveUnread(ctx, head)
		}
		return nil
	}
	if head.whole() {
		if err := r.answerWholeRead(ctx, head); err != nil {
			r.Logger.Warn("ci reconcile did not mark the issues that hold a pull request whose head it read whole, so its whole-read request stands",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		}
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
		if head.stamped || head.capped {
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

func (r *Reconciler) takeUpWholeReadVia(ctx context.Context, writer Writer, head unreadHead, c *counts) *stop {
	fail := func(err error) {
		githubreads.NoteFailure(ctx, err)
		fields := []any{"repository", head.repo, "read_via", head.via, "pr", head.number, "sha", head.sha, "error", err}
		if permanentVerifyFailure(err) {
			c.gaveUp++
			r.Logger.Warn("ci reconcile dropped a whole read through the repository its row was read through: no later read of it mends its failure", fields...)
			r.clearWholeRead(ctx, head)
			return
		}
		c.failed++
		retry := r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read a head whole through the repository its row was read through", append(fields, "retry_in", retry.String())...)
	}
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.via))
	if err != nil {
		c.gaveUp++
		r.Logger.Warn("ci reconcile dropped a whole read through a repository whose name GitHub does not allow",
			"repository", head.repo, "read_via", head.via, "pr", head.number, "error", err)
		r.clearWholeRead(ctx, head)
		return nil
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		return at
	}
	if current, err := r.stillCurrent(ctx, r.Pool, head); err != nil || !current {
		if err != nil && !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, owner, name)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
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
		return at
	}
	number := strconv.Itoa(head.number)
	pull := pullHead{token: token, scope: scope, owner: owner, repo: name, number: number, sha: head.sha, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return at
		}
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	if gitHubOwner, gitHubName, ok := r.learnGitHubName(head.via, answer.suites); ok {
		pull.owner, pull.repo = gitHubOwner, gitHubName
	}
	before, _ := writer.ReadHead(pull.owner, pull.repo, number, head.sha)
	if err := r.readWorkflowRuns(ctx, pull, before, &answer, c); err != nil {
		return r.stopAt(err, scope)
	}
	c.heads++
	c.mark(pull)
	var changed, landed bool
	wrote, err := r.writeUnderHeadLock(ctx, head.repo, head.number, head.sha, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.stillCurrent(ctx, tx, head)
	}, func(ctx context.Context) {
		changed, landed = r.record(ctx, writer, pull, answer)
	})
	switch {
	case err != nil:
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	case !wrote:
		return nil
	}
	if changed {
		c.records++
	}
	if !landed {
		c.failed++
		r.headFailed(head, r.clock())
		return nil
	}
	if answer.workflowsUnread {
		c.failed++
		r.headWorkflowFailed(head, r.clock())
		return nil
	}
	if err := r.answerWholeRead(ctx, head); err != nil {
		r.Logger.Warn("ci reconcile did not mark the issues that hold a pull request whose head it read whole, so its whole-read request stands",
			"repository", head.repo, "read_via", head.via, "pr", head.number, "sha", head.sha, "error", err)
		return nil
	}
	delete(r.headWaits, head.waitKey())
	return nil
}

func deadlineText(at pgtype.Timestamptz) string {
	if at.InfinityModifier == pgtype.Infinity {
		return "infinity"
	}
	return at.Time.UTC().Format(time.RFC3339)
}

const notWaitingExpired = `not (` + leftForLater + ` and ` + expiryRead + `)`

const dueHeadsQuery = `
	select h.repo, h.number, h.head_sha, h.ci_head_version, ` + currentCIStamp + `, h.ci_record_expires_at, ` + expiryColumns + `,
		` + delivery.CIOrdinaryRecordRepo + `
	from pull_request_heads h
	where h.state = 'open' and h.head_sha <> '' and h.ci_gave_up_sha is distinct from h.head_sha
	  and (h.ci_record_expires_at is not null or h.ci_read_sha = h.head_sha)
	  and (h.ci_record_expires_at <= now() or (h.ci_read_sha = h.head_sha and h.ci_record_expires_at is null))
	  and ` + notLeftUnread + `
	  and ` + notWaitingExpired + `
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
		// dueHeads lists each row for its own CI record, so the expiry line takes up its own
		// read (expiryLine, takeUpHead).
		head.ownRead = true
		var overdue float64
		if err := rows.Scan(&head.repo, &head.number, &head.sha, &head.headVersion, &head.stamped, &head.expiresAt, &head.capped, &overdue, &head.recordRepo); err != nil {
			return nil, err
		}
		head.overdue = time.Duration(overdue * float64(time.Second))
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
		case exists && !head.expiresAt.Valid:
			r.advanceExpiry(ctx, head, r.recordExpiry(writer, created))
		case exists && !reading:
		case reading && head.capped:
			left := head
			if exists {
				var ok bool
				if left, ok = r.leaveExpired(ctx, head); !ok {
					break
				}
			} else if wait := r.headWaits[head.waitKey()]; wait.failures == 0 && wait.workflowFailures == 0 {
				delete(r.headWaits, head.waitKey())
			}
			left.expired = true
			remember(&expired, left.key(), left)
		case exists:
			r.leaveExpired(ctx, head)
		case reading:
			if left, ok := r.leaveExpired(ctx, head); ok {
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
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.ordinaryRecordRepo()))
	return owner, name, err == nil
}

func (h unreadHead) ordinaryRecordRepo() string {
	if h.recordRepo != "" {
		return h.recordRepo
	}
	return h.repo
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
		r.Logger.Warn("ci reconcile did not leave unread a head whose CI record is gone or past its deadline", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return unreadHead{}, false
	}
	// Main dropped the wait of the row whose record expired, which held the row's own read: here
	// the wait the own read keys (waitKey; ownWaitRepo in the pass's queries), the one wait of a row
	// read through read_via, whose own wait is keyed by the row's own repository, which is also its
	// ordinary CI record repository. A wait of the row's other repository, such as the fork's after
	// the CI repair stopped naming the fork alone, is kept, as main kept the wait of the fork's own row.
	key := head.waitKey()
	if wait := r.headWaits[key]; wait.failures == 0 && wait.workflowFailures == 0 {
		delete(r.headWaits, key)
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
		    and `+notLeftUnread+`
		    and `+notWaitingExpired+`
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
		select check_states_owe_ci_pull_request(advanced.repo, advanced.number) from advanced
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
	c.marksRead = err == nil
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile did not read the webhook marks of the CI bucket", "error", err)
		}
		if !unreadable(err) {
			return bucketMarks{}
		}
		r.marksUnreadAt = now
	}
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
	if c.marks && !carriage.Overflowed && carriage.AskedWaits {
		carriage.Carried, carriage.Created = false, time.Time{}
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
