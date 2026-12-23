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
	outcomeComplete  PassState = "complete"
	outcomeDeadline  PassState = "deadline"
	outcomeRateLimit PassState = "rate_limit"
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

const insertPass = `
	insert into ci_reconcile_passes (instance, started_at) values ($1, now())
	returning id`

const updatePass = `
	update ci_reconcile_passes set
		ended_at = now(),
		outcome = $2,
		rest_requests = $3,
		records = $4,
		heads = $5,
		heads_known = $6
	where id = $1`

const prunePasses = `delete from ci_reconcile_passes where started_at < now() - make_interval(secs => $1)`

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

func (r *Reconciler) endPass(id int64, c *counts, at *stop, cancelled bool) {
	if id == 0 {
		return
	}
	ctx, done := duty.LeaseCall()
	defer done()
	if _, err := r.Pool.Exec(ctx, updatePass, id, string(passOutcome(c, at, cancelled)),
		c.restRequests, c.records, c.heads, c.unread); err != nil {
		r.Logger.Warn("ci reconcile pass recorded no end", "pass", id, "error", err)
	}
	if _, err := r.Pool.Exec(ctx, prunePasses, PassRetention.Seconds()); err != nil {
		r.Logger.Warn("ci reconcile passes older than the retention were not pruned", "error", err)
	}
}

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
	ID        int64       `json:"id"`
	Instance  string      `json:"instance"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	State     PassState   `json:"state"`
	Counts    *PassCounts `json:"counts"`
}

// PassCounts is what one pass did, four of the numbers its one log line carries.
type PassCounts struct {
	RESTRequests int `json:"rest_requests"`
	Records      int `json:"records"`
	Heads        int `json:"heads"`
	HeadsKnown   int `json:"heads_known"`
}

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
		newest := len(passes) == 0
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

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
