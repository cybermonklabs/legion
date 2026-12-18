package cireconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The record every pass leaves in ci_reconcile_passes (migration
// 20261110030133_ci_reconcile_passes), beside the one INFO line it logs.
//
// The line is all a pass says in the log, and a container log rotates: the production
// pod's reached back 45 minutes, nine passes, which is not enough to answer why a head read six
// hours ago still has no check. So each pass writes a row when it starts and fills the rest in
// when it ends, and GET /api/v1/ci-reconcile/passes reads the last day of them back out
// (RecentPasses), and GET /api/v2/ci-reconcile-passes those within the window it names, the last
// day where it names none (Passes). A row costs one insert and one update per five minutes and is
// kept for PassRetention, which is twice the day either route reads where no window is named, so a
// pass that is still being read about is never pruned out from under the reader.
const (
	// PassWindow is how far back the route reads: the passes of the last day.
	PassWindow = 24 * time.Hour
	// PassRetention is how long a row is kept. Twice the window, so the oldest pass the route
	// answers has a day of life left in it, and a deployment whose passes all ran can see the
	// one before the oldest it reports.
	PassRetention = 48 * time.Hour
)

// PassState is what a pass's row reads as: how the pass ended, for a row with an end time, and
// how a row without one reads (RecentPasses). The first four are the whole set the table's own
// check holds the outcome column to; the two below them are read off the row rather than
// written to it, since a pass that never recorded its end wrote no outcome at all.
type PassState string

const (
	// outcomeComplete is a pass that took up every head it set out to take up in this interval
	// and ended of its own accord.
	outcomeComplete PassState = "complete"
	// outcomeDeadline is a pass its own five-minute bound cut short, which leaves the heads it
	// did not reach for the next pass.
	outcomeDeadline PassState = "deadline"
	// outcomeRateLimit is a pass a shared GitHub rate limit ended where it stood.
	outcomeRateLimit PassState = "rate_limit"
	// outcomeCancelled is a pass the caller whose loop runs it cancelled, which is the process
	// shutting down. It is recorded apart from the three above because the pass did not finish
	// what it set out to read and nothing in its counts says so: the heads it never reached
	// were not read, and a reader of a row that said `complete` would take the gap they leave
	// for a pass that found nothing there.
	outcomeCancelled PassState = "cancelled"

	// PassStateRunning is a row with no end time whose pass is still running: its process is
	// live, the lease is held and it is the newest row (RecentPasses says why all three).
	PassStateRunning PassState = "running"
	// PassStateAbandoned is a row with no end time whose pass is not running: the process was
	// killed between the pass's start and its end, so nothing ever wrote the end. Nothing
	// repairs such a row -- the prune deletes it with the rest after PassRetention -- because
	// no later pass knows what this one had done when it died.
	PassStateAbandoned PassState = "ended_without_completing"
)

// PassOutcomes are the stored outcomes; running and abandoned are read-time states.
var PassOutcomes = []PassState{outcomeComplete, outcomeDeadline, outcomeRateLimit, outcomeCancelled}

// insertPass opens a pass's row. The counts and the outcome are left null: a pass that has not
// ended has counted nothing, and a zero would read as a pass that found nothing to do. So are the
// three columns of what it owes a CI read, which it reads as it takes its heads up.
const insertPass = `
	insert into ci_reconcile_passes (instance, started_at) values ($1, now())
	returning id`

// updatePass closes it, with the counts the pass's one log line carries that the row keeps and the
// outcome, which the line does not: a cancelled pass logs the same line as a complete one. The
// columns a release before this one also filled -- the GraphQL queries and points, the REST reads
// answered 304, the heads read over REST and the cursor -- belong to the open pull request listing
// that release walked, and are left null: the release before this one still writes them while the
// two serve side by side (cmd/dispatch/README.md, "Two builds at once"), and no answer reads them.
//
// It also writes what the pass's read of the heads it owes a CI read answered (readOwed), which
// every process's database sampler serves (store.DBSampler): owed_read_at, when the read answered,
// null where the pass ended before it; oldest_owed_event_at, the oldest event of the dated heads
// owed, null where none was; and owed_undated, how many owed heads had no event, null where there
// was no read. A pass a limit or an unbound CI record writer ended before its heads leaves all
// three null, which the sampler reads as not measured rather than as nothing owed.
const updatePass = `
	update ci_reconcile_passes set
		ended_at = now(),
		outcome = $2,
		rest_requests = $3,
		records = $4,
		heads = $5,
		heads_known = $6,
		owed_read_at = $7,
		oldest_owed_event_at = $8,
		owed_undated = $9
	where id = $1`

// prunePasses deletes the rows past PassRetention. It runs with the pass that ends rather than on
// a loop of its own: the passes are the only writer of this table, so there is nothing to prune
// between two of them, and a deployment whose pass has stopped running has a dead loop to look at
// rather than a table to tidy.
const prunePasses = `delete from ci_reconcile_passes where started_at < now() - make_interval(secs => $1)`

// beginPass writes the row this pass fills in when it ends, and answers its id; zero is no row,
// which every later step of the pass reads as nothing to record.
//
// A pass writes no row before its process holds one in the registry of live server processes.
// The registry row is what says whether a pass with no end time is still running (RecentPasses),
// and cmd/dispatch registers the process after it has started its loops -- registration waits for
// a live peer whose signing keys do not match to lapse, and the loops must not wait on that --
// so the first pass or two of a process can run before its instance id exists. Such a pass logs
// its line and records nothing, which is honest: a row naming no process could never be read as
// running or as ended without completing.
//
// It writes on a bounded context of its own, the one endPass writes on (duty.LeaseCall), and
// never on the pass's. The pass's caller cancels the pass's context when the process shuts down.
// Were the insert on the pass's context, a cancellation while the insert was in flight -- after
// Postgres had committed the row but before the pass had read its id back -- would fail that read
// and part the pass from its row. The pass would close nothing, and the row would read as
// PassStateAbandoned once the pass was over (until then RecentPasses would read it as running).
// That would report a process killed in the middle of a pass instead of a pass its caller
// cancelled, which records outcomeCancelled. Within its five-second bound, a pass whose row was
// written holds that row's id: the bound is a deadline, and pgx fails the read on a deadline as
// it does on a cancellation, so an insert Postgres takes longer than that to answer parts the
// pass from its row in the same way.
//
// r.Pool.QueryRow acquires its connection from the shared pool on that same context, so the
// five-second bound also limits the wait for a connection. The pass's own context used to bound
// that wait only at the pass's interval. A pass that gets no connection within the bound writes
// no row, logs "ci reconcile pass recorded no start", and records nothing at its end (endPass
// skips an id of zero).
func (r *Reconciler) beginPass() int64 {
	if r.Instance == nil {
		return 0
	}
	instance := r.Instance()
	if instance == "" {
		return 0
	}
	ctx, done := duty.LeaseCall()
	defer done()
	var id int64
	if err := r.Pool.QueryRow(ctx, insertPass, instance).Scan(&id); err != nil {
		r.Logger.Warn("ci reconcile pass recorded no start", "instance", instance, "error", err)
		return 0
	}
	return id
}

// endPass closes the row beginPass opened and prunes the rows past PassRetention. id of zero is a
// pass that opened none, which records nothing and prunes nothing: the prune belongs to a pass
// that wrote, so a process with no registry row never deletes another process's record.
//
// at is the rate limit that ended the pass, nil for a pass no limit stopped, and cancelled says
// the caller whose loop runs the pass cancelled it, which is the process going down.
func (r *Reconciler) endPass(id int64, c *counts, at *stop, cancelled bool) {
	if id == 0 {
		return
	}
	// The end is recorded on a context detached from the pass's own and bounded at five
	// seconds, which is duty.LeaseCall, the context a lease's own statements run on, taken here
	// for the same two reasons.
	//
	// Detached, because the pass's own context is the one thing that is reliably dead at this
	// moment. A pass is bound at its loop's interval, and a pass that ran out of that bound is
	// precisely the pass whose row must say so: recording its end on a context whose deadline
	// has passed would write nothing at all and leave a row that reads as a pass that vanished,
	// which is the one state this record exists to tell apart from a deadline. The same holds
	// for a shutdown that cancelled the pass.
	//
	// Bounded, because a statement with no deadline at all wedges the loop's goroutine on a
	// half-open connection, where a send draws neither an answer nor an error, while an update
	// of one row by its primary key answers at once on a connection that works.
	ctx, done := duty.LeaseCall()
	defer done()
	var owedReadAt, oldestOwed *time.Time
	var owedUndated *int
	if c.owed != nil {
		owedReadAt, oldestOwed, owedUndated = &c.owed.readAt, c.owed.oldest, &c.owed.undated
	}
	if _, err := r.Pool.Exec(ctx, updatePass, id, string(passOutcome(c, at, cancelled)),
		c.restRequests, c.records, c.heads, c.unread, owedReadAt, oldestOwed, owedUndated); err != nil {
		r.Logger.Warn("ci reconcile pass recorded no end", "pass", id, "error", err)
	}
	if _, err := r.Pool.Exec(ctx, prunePasses, PassRetention.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile passes older than the retention were not pruned", "error", err)
	}
}

// passOutcome is how the pass ended, as the row records it. A rate limit outranks the bound: a
// pass both stopped reading at a limit and ran out of its interval is a pass the limit ended,
// since what it would have done with the time left is nothing. A cancellation is read after
// both, so it displaces only outcomeComplete: a pass that had already stopped reading at a
// limit or at its own bound was over before its caller's shutdown reached it, and the limit or
// the bound is what ended it. What a cancellation must never be read as is a pass that
// finished.
func passOutcome(c *counts, at *stop, cancelled bool) PassState {
	switch {
	case at != nil:
		return outcomeRateLimit
	case c.deadline:
		return outcomeDeadline
	case cancelled:
		return outcomeCancelled
	default:
		return outcomeComplete
	}
}

// PassRecord is one row of ci_reconcile_passes as GET /api/v1/ci-reconcile/passes and GET
// /api/v2/ci-reconcile-passes answer it.
type PassRecord struct {
	// ID is the row's own identity, which orders two passes that started in the same instant.
	ID int64 `json:"id"`
	// Instance is the server_processes instance id of the process that ran the pass. The
	// process may be long gone: the row outlives it by up to PassRetention.
	Instance string `json:"instance"`
	// StartedAt is when the pass started and EndedAt when it ended, null for a pass that is
	// running and for one that died before it could record its end. State tells those apart.
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// State is the pass's own outcome once it has ended, and PassStateRunning or
	// PassStateAbandoned for a row with no end time.
	State PassState `json:"state"`
	// Counts is what the pass did, null until it ended.
	Counts *PassCounts `json:"counts"`
}

// PassCounts is what one pass did, four of the numbers its one log line carries.
type PassCounts struct {
	// RESTRequests is the REST reads the pass sent GitHub.
	RESTRequests int `json:"rest_requests"`
	// Records is the CI records the pass changed, one per head however many objects it wrote.
	Records int `json:"records"`
	// Heads is the heads the pass read from GitHub whole, and HeadsKnown the heads the pass took
	// up: the open heads an event left unread for CI, and beside the older listener, where the
	// process knows which listener ran in the last hour, every open head, stamped or not; each one
	// it found recorded by the webhooks already, each one it read, and each one whose read failed.
	Heads      int `json:"heads"`
	HeadsKnown int `json:"heads_known"`
}

// recentPasses reads the rows of the last PassWindow, newest first, each with whether the process
// that wrote it is still live by the registry's own clock.
const recentPasses = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`

// RecentPasses is the CI reconcile passes of the last PassWindow, newest first, each process
// judged live by liveWindow: processes.LiveWindow on every server the deployment builds.
//
// A row with no end time is read as still running only while all three of these hold, and as
// PassStateAbandoned otherwise:
//
//   - the process that wrote it is live, which is its server_processes heartbeat within
//     liveWindow of the database's now(). A process killed mid-pass leaves both its
//     registry row and this one behind, and only the heartbeat says which of the two kinds of
//     silence this is;
//   - the `ci-reconcile` lease is held by some session. A pass runs under that lease for the
//     whole of its life (duty.Exclusive), so a lease nobody holds is a pass nobody is running;
//   - it is the newest row. One process runs one pass at a time, and the lease keeps the
//     processes to one pass between them, so an older row with no end time is a pass that was
//     already over when the row above it began, whatever the lease and the heartbeat say.
//
// No one of the three is enough on its own, which is why all three are read. A killed process's
// registry row stays live for up to liveWindow after its last heartbeat. A lease is a
// session-level advisory lock, and a session the database has not yet reaped still holds it, so
// a held lease is not proof that a pass is running either. And neither would notice a row the
// pass after it has already overtaken. The newest row of a live process under a held lease is the
// one row all three agree about.
//
// The lease is read once for the whole answer rather than per row: it is one fact about the
// database at the moment of the read, and the rows are read in one statement beside it.
func RecentPasses(ctx context.Context, pool *store.Pool, liveWindow time.Duration) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, Lease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, recentPasses, liveWindow.Seconds(), PassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []PassRecord{}
	for rows.Next() {
		pass, live, err := scanPass(rows)
		if err != nil {
			return nil, err
		}
		// The rows come newest first, so the first of them is the newest row there is: a row
		// outside this window cannot be newer than one inside it.
		newest := len(passes) == 0
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

// passesWithin reads the rows that started at or after $2, or PassWindow ($4) before the
// database's now() where $2 is null, and before $3 where it is not null, newest first: each with
// whether the process that wrote it is still live by the registry's own clock, and whether it is
// the newest row the table holds, inside the window or not.
const passesWithin = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false),
	       p.id = (select n.id from ci_reconcile_passes n order by n.started_at desc, n.id desc limit 1)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at >= coalesce($2::timestamptz, now() - make_interval(secs => $4))
	  and ($3::timestamptz is null or p.started_at < $3)
	order by p.started_at desc, p.id desc`

// Passes is the CI reconcile passes that started within [from, to), newest first, which GET
// /api/v2/ci-reconcile-passes answers: from nil is PassWindow before the database's now(), and to
// nil no end at all. The rows are kept for PassRetention, so a window reaching further back than
// that holds none of what came before it.
//
// A row with no end time is read as RecentPasses reads it, running only while its process is live
// by liveWindow, the lease is held and it is the newest row, but the newest row is the table's
// rather than the window's: a window that ends before the newest pass began holds no row that pass
// has not overtaken, so the first row of such a window is no pass still running.
func Passes(ctx context.Context, pool *store.Pool, liveWindow time.Duration, from, to *time.Time) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, Lease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, passesWithin, liveWindow.Seconds(), from, to, PassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []PassRecord{}
	for rows.Next() {
		var newest bool
		pass, live, err := scanPass(rows, &newest)
		if err != nil {
			return nil, err
		}
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

// passState is the state the route answers: the outcome the pass recorded, or, for a row with no
// end time, whether the three liveness facts hold (RecentPasses, Passes).
func passState(pass PassRecord, running bool) PassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return PassStateRunning
	default:
		return PassStateAbandoned
	}
}

// scanPass reads one row, with whether its process is live, and each column the statement selects
// after those into more. The counts are null exactly while the pass has not ended, which the
// table's own check holds to the end time, so the statement reads each of them through a coalesce
// to its own zero and the outcome, the one column that says which kind of row this is, is the one
// nullable scan: a row with no outcome is a pass that has not ended, whose counts the answer leaves
// null.
func scanPass(row pgx.Row, more ...any) (pass PassRecord, live bool, err error) {
	var outcome *string
	var counts PassCounts
	columns := append([]any{&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live}, more...)
	if err := row.Scan(columns...); err != nil {
		return PassRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = PassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
