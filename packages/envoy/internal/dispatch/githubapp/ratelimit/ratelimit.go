// Package ratelimit is the GitHub rate limits every Dispatch process obeys together: one row of
// github_rate_limits (migration 0160) per scope, judged by the database's clock.
//
// GitHub budgets the App and each installation, not a process, and warns that requests sent while
// limited may get the integration banned. So a limit one process meets is recorded here, and every
// process reads it before it sends anything under that scope: githubapp.Client through the Limits
// it is given (Wait and Record; RecordRESTPrimary and SharedWait for a REST call's primary limit,
// which GitHub counts apart from GraphQL points; and Strike for a secondary limit, which GitHub
// shares between an installation's REST calls and its GraphQL queries), and the webhook redelivery
// sweep for its own doubling backoff (Strike, InForce, Get and Clear). The database's now() is the
// one clock both processes read, as embeddings_rate_limit's is (migration 0078), so they agree on
// when a limit ends whatever their hosts' clocks say.
//
// Each write says why the hold was set, which process set it and when it began: the row's
// cause (Cause: GitHub's primary limit, its secondary limit, the redelivery sweep's floor under
// the App's budget, or the sweep's own back-off), its set_by, the
// process (githubrate.ProcessName), and its started_at. A row holds two holds, the one a REST call
// waits for (until) and the one that holds every transport (shared_until). They are one hold but
// on a row a REST call's primary limit holds past the second (Limit.RESTOnly): the row's three then
// name the REST hold, and the hold of every transport is a secondary limit, the one limit that
// moves it on such a row, with its own start (shared_started_at). Each name their hold: a write
// that leaves an end already recorded later leaves them as they were, and a write that extends a
// live hold of the same cause keeps its start, so one continuous hold keeps one start whoever
// extends it. Record, RecordRESTPrimary and Strike return the hold they set or extended, and the
// writer that wrote it, and no other, hands it to its process's github_rate messages (HoldOf): a
// process that only reads a row reports nothing, and two processes that write one live row report
// one hold, since a hold's id is its scope and its start (githubrate.HoldID).
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Cause is why a hold was set, which every write records (githubrate.Cause): GitHub's primary
// limit (githubrate.CausePrimaryLimit), its secondary limit (CauseSecondaryLimit), the webhook
// redelivery sweep's floor under the App's budget (CauseBudgetFloor), or the sweep's own back-off
// after rate-limited answers in a row (CauseOwnBackoff).
type Cause = githubrate.Cause

// Store reads and writes github_rate_limits on a pool.
type Store struct {
	pool *store.Pool
	// setBy is the process each row this Store writes names as the one that set its hold.
	setBy string
}

// Option configures a Store New builds.
type Option func(*Store)

// SetBy names the process a Store's writes record as the one that set each hold (set_by), in
// place of githubrate.ProcessName, for a test that runs two Dispatch processes in one binary.
func SetBy(name string) Option { return func(s *Store) { s.setBy = name } }

// New returns the store on pool, naming this process (githubrate.ProcessName) in each row it
// writes unless SetBy names another.
func New(pool *store.Pool, options ...Option) *Store {
	s := &Store{pool: pool, setBy: githubrate.ProcessName()}
	for _, option := range options {
		option(s)
	}
	return s
}

// Held is where a hold on one scope goes in the github_rate messages, and what it stops: the
// writer of the hold names it from the scope it wrote (githubapp.Client's heldScope, the redelivery
// sweep's own App).
type Held struct {
	// Key is the scope of the message that carries the hold, the key the process's
	// githubrate.Counter counts that scope's calls under: an installation's id, githubrate.AppKey
	// of an App, or githubrate.None for a hold on a user.
	Key string
	// Kind and ID are the hold's own scope: githubrate.ScopeInstallation, ScopeApp or ScopeUser,
	// and the installation's, the App's or the user's id.
	Kind githubrate.ScopeKind
	ID   string
	// Stops is what the hold stops: githubrate.StopsAll, every call of its scope;
	// githubrate.StopsResource, the calls of one rate resource, named by StopsName; or
	// githubrate.StopsCaller, the calls of one caller kind, named by StopsName.
	Stops     githubrate.Stops
	StopsName string
}

// HoldOf is the hold a write left in limit's row, as held names its scope, for the next
// github_rate message of held.Key (githubrate.Accumulator.AddHold), whatever has become of it by
// then, so a hold set and ended between two messages is in the second: its id is the row's scope
// and start, and it runs to the row's end, with its cause. struck is the run of strikes the write
// left (Limit.Strikes for a Strike), and zero for a Record.
func HoldOf(limit Limit, held Held, struck int) githubrate.Hold {
	return githubrate.Hold{
		HoldID: githubrate.HoldID(limit.Scope, limit.StartedAt), ScopeKind: held.Kind, ScopeID: held.ID,
		Stops: held.Stops, StopsName: held.StopsName, StartedAt: limit.StartedAt, Until: limit.Until,
		Cause: limit.Cause, Detail: detail(limit.Cause, struck),
	}
}

// detail is a hold's line of detail in a github_rate message: what its cause is, and, for one a
// strike set, the run of answers it follows.
func detail(cause Cause, struck int) string {
	switch cause {
	case githubrate.CausePrimaryLimit:
		return "GitHub answered that no request is left until its limit resets"
	case githubrate.CauseSecondaryLimit:
		if struck > 1 {
			return fmt.Sprintf("GitHub answered with its secondary rate limit, %d times in a row", struck)
		}
		return "GitHub answered with its secondary rate limit"
	case githubrate.CauseBudgetFloor:
		return "the App's budget is under its floor until it resets"
	case githubrate.CauseOwnBackoff:
		if struck > 1 {
			return fmt.Sprintf("backing off after %d rate-limited answers in a row", struck)
		}
		return "backing off after a rate-limited answer"
	}
	return ""
}

// TakeGraphQLSlot acquires the installation's lane on the same pool all local clients share.
func (s *Store) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	return s.pool.TakeGraphQLSlot(ctx, installation, bulk)
}

// Limit is one scope's row as it was read or written.
type Limit struct {
	Scope string
	// Until is when a request under Scope may be sent again, by the database's clock. From
	// SharedInForce and Strike it is when a GraphQL query may; a REST call can wait longer (Wait).
	Until time.Time
	// Wait is Until less the database's now() when the row was read or written: how long the limit
	// had left then, zero or less once it has passed.
	Wait time.Duration
	// Strikes counts the limits Strike recorded with no Clear and no StrikeReset of quiet in
	// between: the run the doubling wait is taken from.
	Strikes int
	// Cause is why the hold Until ends was set, and empty for a row an older build wrote.
	Cause Cause
	// StartedAt is when the hold Until ends began, by the database's clock: the write that set its
	// end on a row with no live hold of its cause. A row an older build wrote and this build has not
	// written since has none, and reads the zero time.
	StartedAt time.Time
	// RESTOnly is whether the hold Until ends holds the scope's REST calls alone: a REST call's
	// primary limit (RecordRESTPrimary) that ends after the part of the hold that holds every
	// transport, which a GraphQL query waits for (SharedWait). It is false for a row read with that
	// part's end (SharedInForce, Strike, Record).
	RESTOnly bool
	// updatedAt is the database's now() at the row's last write (every write of a limit), which
	// Wait answers as the limit's identity.
	updatedAt time.Time
	// revision is the row's revision as read (migration 20261222194400), zero on a row no write
	// has touched since that migration.
	revision int64
}

// columns is what a read or write returns, in Limit's order, but where it reads sharedColumns.
const columns = `scope, until, extract(epoch from until - now()), strikes, coalesce(cause, ''), started_at, updated_at, coalesce(revision, 0), ` + restOnly

// sharedEnd is the end of the part of a row's hold that holds every transport (migration
// 20261222194400): until on a row whose shared_until no write has set.
const sharedEnd = `coalesce(shared_until, until)`

// restOnly is whether a row's until ends after the part of its hold that holds every transport:
// the row holds a REST call's primary limit past that part.
const restOnly = `until > ` + sharedEnd

// sharedCause and sharedStarted are the cause and the start of the part of a row's hold that
// holds every transport. On a row a REST call's primary limit holds past it (restOnly), that part
// is a secondary limit, the one limit that moves shared_until on a row a REST primary limit holds:
// a REST call's secondary limit (Record) or a query's (Strike) under the same scope. Its start is
// shared_started_at (migration 20261223003600), and none, the zero time, where no write of this
// build has set it: a build before that column moves shared_until and writes no start, and the
// row's own start is the REST hold's, another hold's. On every other row it is the row's one hold,
// with the row's cause and start.
const (
	sharedCause   = `case when ` + restOnly + ` then '` + string(githubrate.CauseSecondaryLimit) + `' else cause end`
	sharedStarted = `case when ` + restOnly + ` then shared_started_at else started_at end`
)

// sharedColumns is columns with the hold that holds every transport in until's place.
const sharedColumns = `scope, ` + sharedEnd + `, extract(epoch from ` + sharedEnd + ` - now()), strikes, coalesce(` + sharedCause + `, ''), ` +
	sharedStarted + `, updated_at, coalesce(revision, 0), false`

func scan(row pgx.Row) (Limit, error) {
	var limit Limit
	var seconds float64
	var started *time.Time
	err := row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &limit.Cause, &started, &limit.updatedAt, &limit.revision, &limit.RESTOnly)
	// At the duration limit, rounding the database's seconds to float64 can push
	// the nanoseconds just past MaxInt64. Saturate before converting to Duration.
	nanos := seconds * float64(time.Second)
	switch {
	case nanos >= math.MaxInt64:
		limit.Wait = math.MaxInt64
	case nanos <= math.MinInt64:
		limit.Wait = math.MinInt64
	default:
		limit.Wait = time.Duration(nanos)
	}
	if started != nil {
		limit.StartedAt = *started
	}
	return limit, err
}

// Wait is how long the limit in force on scope has left, zero when none is, and when it was last
// recorded. It is the read githubapp.Client makes before every REST call it sends, and before
// every query on a GraphQL scope. recorded is the row's last write by any process, so it names one
// limit: time passing leaves it alone, while a limit recorded again (a new one, or one extended)
// changes it.
func (s *Store) Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.InForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

// SharedWait is Wait for a GraphQL query: SharedInForce's limit on scope.
func (s *Store) SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.SharedInForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

// InForce returns, of the limits in force on scopes, the one that ends last; found is false when
// none is.
func (s *Store) InForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	return s.inForce(ctx, columns, `until`, scopes)
}

// SharedInForce is InForce for a GraphQL query, which GitHub counts against a primary limit apart
// from the REST calls of the same token: it reads the end of the part of each hold that holds
// every transport (sharedEnd), which a REST primary limit (RecordRESTPrimary) does not move.
func (s *Store) SharedInForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	return s.inForce(ctx, sharedColumns, sharedEnd, scopes)
}

func (s *Store) inForce(ctx context.Context, columns, end string, scopes []string) (limit Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `
		select `+columns+` from github_rate_limits
		where scope = any($1) and `+end+` > now()
		order by `+end+` desc
		limit 1
	`, scopes))
	if errors.Is(err, pgx.ErrNoRows) {
		return Limit{}, false, nil
	}
	if err != nil {
		return Limit{}, false, fmt.Errorf("read the GitHub rate limit of %v: %w", scopes, err)
	}
	return limit, true, nil
}

// Get returns scope's row whether or not its limit is still in force; found is false when scope
// has none.
func (s *Store) Get(ctx context.Context, scope string) (limit Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `select `+columns+` from github_rate_limits where scope = $1`, scope))
	if errors.Is(err, pgx.ErrNoRows) {
		return Limit{}, false, nil
	}
	if err != nil {
		return Limit{}, false, fmt.Errorf("read the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, true, nil
}

// setsEnd is, in a write's update of a row that exists, whether the write sets the end the row
// holds after it: an end at or after the one recorded, newUntil being the write's own. A row with
// no cause, which an older build wrote, takes the write's too. The update's expressions read the
// row as it was, so l.until is the end recorded before the write.
func setsEnd(newUntil string) string { return newUntil + ` >= l.until or l.cause is null` }

// The end, the cause and the start of the part of the row's hold that holds every transport, as
// the row held them before a write: sharedEnd, sharedCause and sharedStarted of the row as it was.
const (
	oldRESTOnly      = `l.until > coalesce(l.shared_until, l.until)`
	oldSharedEnd     = `coalesce(l.shared_until, l.until)`
	oldSharedCause   = `case when ` + oldRESTOnly + ` then '` + string(githubrate.CauseSecondaryLimit) + `' else l.cause end`
	oldSharedStarted = `case when ` + oldRESTOnly + ` then l.shared_started_at else l.started_at end`
)

// sharedStart is the start of the part of the row's hold that holds every transport after a write
// whose own end of it is newEnd: kept while the write extends a live hold of the same cause, or
// leaves an end already recorded later, and now() where the write sets the end of a new hold: on
// a row whose hold has ended, or one of another cause, or one an older build wrote, which names
// no cause. So one continuous hold keeps the start its first write gave it, whichever process
// extends it. A hold with no start of its own (sharedStarted), which a build before
// shared_started_at set inside a REST-only hold, is taken as a new hold that starts at this write.
func sharedStart(newEnd string) string {
	return `case when (` + newEnd + ` >= ` + oldSharedEnd + ` or (` + oldSharedCause + `) is null)
			and not (` + oldSharedEnd + ` > now() and (` + oldSharedCause + `) is not distinct from excluded.cause)
			then now() else coalesce(` + oldSharedStarted + `, now()) end`
}

// heldBy is the update of the row's cause, set_by, started_at and shared_started_at by a write that
// moves both ends to newEnd or leaves later ends already recorded, Record's and Strike's. Where it
// sets until (setsEnd) the row holds one hold after it, the hold of every transport, so the row
// takes the write's cause and process and that hold's start (sharedStart); where it leaves a later
// until, the REST hold keeps its own. shared_started_at holds that hold's start where a REST call's
// primary limit still holds past it, and is null where the row holds one hold.
func heldBy(newEnd string) string {
	start := sharedStart(newEnd)
	return `cause = case when ` + setsEnd(newEnd) + ` then excluded.cause else l.cause end,
		set_by = case when ` + setsEnd(newEnd) + ` then excluded.set_by else l.set_by end,
		started_at = case when ` + setsEnd(newEnd) + ` then ` + start + ` else coalesce(l.started_at, now()) end,
		shared_started_at = case when l.until > greatest(` + oldSharedEnd + `, ` + newEnd + `) then ` + start + ` end`
}

// heldByREST is heldBy for a REST call's primary limit, which moves until alone (RecordRESTPrimary):
// the row takes the write's cause and process where it sets until, and its start where it begins a
// new REST hold: on a row whose hold has ended, or one of another cause, or one an older build
// wrote. The part of the hold that holds every transport stays where it was, and where the REST
// hold now ends after it, shared_started_at keeps that part's start, which the row's start named
// while the two were one hold.
func heldByREST(newUntil string) string {
	return `cause = case when ` + setsEnd(newUntil) + ` then excluded.cause else l.cause end,
		set_by = case when ` + setsEnd(newUntil) + ` then excluded.set_by else l.set_by end,
		started_at = case when (` + setsEnd(newUntil) + `) and not (l.until > now() and l.cause is not distinct from excluded.cause)
			then now() else coalesce(l.started_at, now()) end,
		shared_started_at = case when greatest(l.until, ` + newUntil + `) > ` + oldSharedEnd + ` then ` + oldSharedStarted + ` end`
}

// Record records that GitHub asked for wait before the next request under scope, from every
// transport, for cause. The limit ends at the later of now() plus wait and a limit already
// recorded: two processes meeting one limit moments apart never shorten it. It writes in a
// transaction of its own, as every write a keyed request makes is: a request whose GitHub call
// meets a limit is one, and the transaction's commit step marks that request's Idempotency-Key
// committed with the write. It returns the hold that holds every transport, the one it set or
// extended, with the write's cause, process and start where it sets that end (heldBy), whose hold
// its caller reports (HoldOf).
//
// Record, RecordRESTPrimary and Strike each add one to shared_until_writes. Migration
// 20261222194400's trigger makes a write that does not, one of an earlier release that knows
// nothing of the limit's kind, hold every transport for the whole hold.
func (s *Store) Record(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	return s.record(ctx, scope, wait, cause, `
		insert into github_rate_limits as l (scope, until, shared_until_writes, updated_at, cause, set_by, started_at)
		values ($1, now() + make_interval(secs => $2), 1, now(), $3, $4, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = greatest(coalesce(l.shared_until, l.until), excluded.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			`+heldBy(`excluded.until`)+`,
			updated_at = now()
		returning `+sharedColumns)
}

// RecordRESTPrimary is Record for the primary limit of a REST call, which GitHub counts apart from
// GraphQL points: it holds the scope's REST calls (Wait) and leaves the part of the hold that holds
// every transport (SharedWait) where it was. It returns the REST hold, whose RESTOnly says whether
// it holds past that part.
func (s *Store) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	return s.record(ctx, scope, wait, cause, `
		insert into github_rate_limits as l (scope, until, shared_until, shared_until_writes, updated_at, cause, set_by, started_at)
		values ($1, now() + make_interval(secs => $2), now(), 1, now(), $3, $4, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = coalesce(l.shared_until, l.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			`+heldByREST(`excluded.until`)+`,
			updated_at = now()
		returning `+columns)
}

// record runs statement, one write of a limit that returns its row, for Record and
// RecordRESTPrimary. The rate limit is independent of the settings write, so the controller
// binding's request-write check does not apply to it; the ordinary keyed-write commit step still
// does.
func (s *Store) record(ctx context.Context, scope string, wait time.Duration, cause Cause, statement string) (Limit, error) {
	ctx = store.WithoutRequestWriteCommit(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, statement, scope, wait.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// StrikeReset is how long a scope must go without a strike before its count starts again at one.
//
// The doubling is for a request that keeps failing on one secondary limit: GitHub asks a client
// that meets one to back off further each time, and the sweep's waits run one, two, four minutes
// and so on to a ceiling of 64. It is not a record of the scope's whole history. Without a reset
// the count only ever rose, since Clear is reached solely by a sweep that found GitHub willing
// again within the one pass that was already backing off, so a scope struck six times over a
// month met its next limit, unrelated to any of them, with a 64-minute wait: an hour of webhook
// redeliveries not made because of a limit six weeks old. After an hour with no strike,
// the next strike starts at one minute again without shortening any hold GitHub named.
const StrikeReset = time.Hour

// strike is Strike's statement: one more strike, and the latest of now() plus GitHub's wait, one
// minute doubled for each strike before this one (up to 64 minutes), and a limit already recorded,
// with the write's cause and process where it sets that end (heldBy).
//
// A scope whose last strike is older than StrikeReset starts again: its count goes to one and
// its wait to a minute, exactly as the insert writes a scope that has no row at all. The clock
// is struck_at (migration 20261110132532), which Strike alone writes, rather than updated_at,
// which every write of the row moves. The two part on a scope that is both struck and recorded:
// an installation's scope holds the secondary limits its queries meet, which are struck because
// GitHub shares them with that installation's REST calls (githubapp.Client.recordGraphQLLimit),
// and every ordinary REST limit of that installation, which Record and RecordRESTPrimary write.
// Read from updated_at, a busy installation's REST limits would hold its run of strikes open for
// ever, and a secondary limit days after the one before it would wait the full 64 minutes for
// limits unrelated to it. The reset is an hour with no strike, which is what StrikeReset says it
// is.
//
// A null struck_at is a scope no strike has been recorded for: every row Record or
// RecordRESTPrimary created and nothing has struck -- an installation's scope that has met the
// ordinary REST limits alone -- and every row struck before the migration added the column, which
// nothing backfilled. The first strike of such a scope begins its run at one minute, which is what
// '-infinity' says in the reset condition below: a scope never struck is further back than any
// hour, so the one condition reads the same in both the places it appears. For a row struck by the
// release before the column, that costs one shorter wait, which the strike after it doubles again.
//
// A strike is a secondary limit, which holds every transport for at least its own wait
// (strikeEnd): shared_until and until each move to it, or stay at a later end already recorded.
// It answers the hold that holds every transport, the one it set or extended, with the write's
// cause and process where it sets the end (heldBy).
var strike = `
	insert into github_rate_limits as l (scope, until, shared_until_writes, strikes, struck_at, updated_at, cause, set_by, started_at)
	values ($1, now() + greatest(make_interval(secs => $2), interval '1 minute'), 1, 1, now(), now(), $4, $5, now())
	on conflict (scope) do update set
		strikes = case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 1 else l.strikes + 1 end,
		until = greatest(l.until, ` + strikeEnd + `),
		shared_until = greatest(coalesce(l.shared_until, l.until), ` + strikeEnd + `),
		shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
		` + heldBy(strikeEnd) + `,
		struck_at = now(),
		updated_at = now()
	returning ` + sharedColumns

// strikeEnd is a strike's own end: now() plus GitHub's wait, or one minute doubled for each strike
// before this one, up to 64 minutes, whichever is later.
const strikeEnd = `now() + greatest(make_interval(secs => $2),
			interval '1 minute' * power(2, case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 0 else least(l.strikes, 6) end))`

// Strike records a limit GitHub answered with under scope, for cause, whose wait doubles with
// every limit met before a Clear or before StrikeReset of quiet, as GitHub asks of a request that
// keeps failing on a secondary limit. It returns the row it wrote, with the end that holds every
// transport, whose hold its caller reports (HoldOf, with the row's Strikes).
func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// PreviewStrike returns the row Strike would write, and writes nothing: Strike's own statement in
// a transaction it rolls back, so the two never differ.
func (s *Store) PreviewStrike(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Limit{}, fmt.Errorf("preview the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("preview the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// Clear deletes limit's row only if nothing has written it since it was read: a limit another
// process recorded meanwhile stands. It matches the row's revision, which every write of any
// release moves, and not updated_at, which two writes can share.
func (s *Store) Clear(ctx context.Context, limit Limit) error {
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where scope = $1 and coalesce(revision, 0) = $2`, limit.Scope, limit.revision); err != nil {
		return fmt.Errorf("clear the GitHub rate limit of %s: %w", limit.Scope, err)
	}
	return nil
}
