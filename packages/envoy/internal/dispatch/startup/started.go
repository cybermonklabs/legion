// Package startup announces on the bus the build the whole Dispatch server fleet serves: one
// server.started envelope each time the commit every live server process serves changes. "Every
// live process" is the registry's (internal/dispatch/processes): a rolling update that has
// replaced some pods but not all is not yet serving the new build, and a pod that restarts on the
// build the fleet already serves announces nothing.
//
// The announcement is a row of server_build_announcements before it is an envelope: whichever
// process finds the fleet agreeing on the commit it serves itself, and the latest row does not
// name, inserts the row with the relation kinds its build writes as tuples; whichever process
// has a connected bus publishes every row not yet published. So a process whose NATS is down
// announces into the table and leaves the publish to the first process whose bus answers. It
// goes directly through the bus client rather than the outbox: it is no issue's, document's or
// project's event, and the outbox publishes only those.
//
// The pass that finds the fleet agreeing on its own commit is also where a change that must wait
// for every live process to serve one build happens (Deps.Agreed): cmd/dispatch's delivery-rank
// cutover, which commits with that agreement in the same transaction.
package startup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// Subject is where Dispatch publishes its fleet's build. The TypeScript constant is
// DISPATCH_SERVER_STARTED_SUBJECT in packages/contracts/src/dispatch-api-limits.ts.
// JetStream acknowledges the publish because the notification stream serves this subject
// (bus.StreamSubjects). The stream's duplicate window recognizes a second publish of one announcement.
const Subject = "notifications.dispatch.server.started"

// Source is the envelope source of every Dispatch publish, this one included.
const Source = "dispatch"

// AnnouncedChannel is the Postgres channel a statement that inserted an announcement notifies at
// its commit, whichever build wrote it (migration 20261222175302_build_announcements_notify): with
// processes.MembershipChannel, the wake of every process's announcer (Run), so a process whose bus
// answers publishes what a process whose bus was down announced, and every process's FleetCommit
// reads the new announcement.
const AnnouncedChannel = "dispatch_build_announced"

// fleetRead is the message of the line a pass logs once it has read the live processes and
// decided whether to announce: at, the database's time it read them by (RFC 3339, to the
// microsecond); processes, how many were live; and commit, the one they all serve, empty where
// they serve none or several.
const fleetRead = "dispatch: read whether every live server process serves one build"

// Payload holds the commit every live server process serves and when the database clock
// showed the fleet serving it (announced_at), in UTC to the second, and the build's lists
// (BuildLists): the event kinds it publishes for the Legion daemon's step and plan writes and the
// fields it adds to events that existed before it. A list the row holds as null, a build of an
// earlier release's, is left out; an empty one is written as []. The server.started envelope uses
// started_at for that time, as DispatchServerStartedPayload defines in
// packages/contracts/src/dispatch-api-events.ts.
type Payload struct {
	Commit    string    `json:"commit"`
	StartedAt time.Time `json:"started_at"`
	BuildLists
}

// BuildLists is what an announced build says it emits, each list as its row of
// server_build_announcements holds it, nil for a row that holds none. Emits is the event kinds the
// build publishes for the Legion daemon's step and plan writes (step.recorded and plan.recorded
// for a build that publishes them); EmitsFields the fields it adds to events that existed before
// it, each `<event type>:<field>` (`result.recorded:observed`, say). A nil list means none, and so
// does an empty one; a build that knows the list writes it even when empty, so a reader tells it
// from a build of an earlier release, which writes none.
type BuildLists struct {
	Emits       []string `json:"emits,omitzero"`
	EmitsFields []string `json:"emits_fields,omitzero"`
}

// announceRetry is how long Run waits before its next pass after a pass that left something it
// could do undone, which no notification will announce the end of: its announce failed, its
// announce or its publish found another process holding announceLock, or an announcement it could
// publish is still unpublished because its bus is down or its publish failed.
const announceRetry = 5 * time.Second

// statementTimeout bounds one pass's announcing transaction, and the read of a pass at a lapse, so
// a database that has stopped answering costs a pass and not the loop: the pass asks for its retry
// (announceRetry).
const statementTimeout = 3 * time.Second

// defaultPublishTimeout bounds one publish: its context, which the bus client gives the reconnect
// wait, the flush and the acknowledgement alike, and once it ends sends nothing. The bus client
// bounds its own publish too, but a client that is still dialling or reconnecting must not hold the
// publish lock (announceLock), and with it every other process's publish, for longer than this:
// the next pass tries again.
const defaultPublishTimeout = 10 * time.Second

// publishPassTimeout bounds a pass's publishing as a whole, its statements and its publishes
// together, so a database link that stalls mid-pass ends the pass rather than the loop.
const publishPassTimeout = 30 * time.Second

// announceLock is the advisory lock a pass takes before it announces and again before it
// publishes, so one process at a time does either: two processes finding the fleet agreeing at
// once insert one row, and two with a connected bus publish it once. The announce takes it inside
// its transaction (pg_try_advisory_xact_lock), and the publish on the connection it holds for its
// pass, session-level and outside any transaction (pg_try_advisory_lock), since its publishes
// wait on the bus for up to publishPassTimeout and no transaction may stay open that long. The two
// forms of one key exclude each other, so a publish in flight still keeps another process's
// announce from inserting, as a build that holds the transaction form across its publishes does.
// A pass that finds the lock held, when it would announce or when it would publish, does neither
// and retries (announceRetry): the holder decides only for the commit it serves itself, and a
// holder that is announcing publishes nothing in that transaction, and nothing at all where its
// bus is down. It is a single 64-bit key ("DANNOUNC"), apart from every other single-key advisory
// lock of the server for the reason processes' registryLock gives, and apart from that one.
const announceLock int64 = 0x44414E4E4F554E43

// unlockAnnouncement gives back the publish's session-level hold of announceLock.
const unlockAnnouncement = `select pg_advisory_unlock($1)`

// Publisher is what an Announcer publishes through: the bus client.
type Publisher interface {
	// Connected reports whether the client has a live connection. A pass whose publisher has none
	// publishes nothing and takes no lock for it, so a process whose NATS is down never holds the
	// publish back from a process whose NATS answers.
	Connected() bool
	// PublishReportingDuplicateWithin publishes the envelope and returns once the stream has
	// acknowledged it, reporting whether the stream already held it. ctx bounds the whole publish,
	// and a publish whose ctx has ended sends nothing.
	PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error)
}

// Deps is what an Announcer reads and publishes through.
type Deps struct {
	// Pool is the shared pool the announcements and the registry are read and written through.
	Pool *store.Pool
	// Publisher publishes announcements; nil where NATS is disabled, and such a process announces
	// into the table and publishes nothing.
	Publisher Publisher
	// Commit is the commit this process serves, the one it registers under (processes.Instance).
	// A process announces a commit only where it is this one, since the kinds it announces are
	// its own build's.
	Commit string
	// TupleKinds answers the relation kinds this build writes as tuples, read when the
	// announcement is inserted: the list graph_edges' tuple arm renders (refs.TupleKinds), which
	// names the installed block schema's pointer kinds and so can change while the process runs.
	// The announcement stores it as tuple_kinds, which is how the release that deletes an old arm
	// of the view reads whether the release a rollback would reach writes that arm's kinds as
	// tuples too; a build of the release before this one inserts no list, and its announcement
	// lists none.
	TupleKinds func() []string
	// MembershipWake and AnnouncedWake are the announcer's wakes, on processes.MembershipChannel
	// and AnnouncedChannel, registered on the process's listener hub before it runs (cmd/dispatch's
	// configureWakes). A nil wake is never signalled, so an Announcer with neither passes at start
	// and at the due times its passes ask for alone.
	MembershipWake <-chan struct{}
	AnnouncedWake  <-chan struct{}
	// Lists is what this build emits (model.RecordEventTypes and model.RecordEventFields). The
	// announcement stores each list in the statement that inserts its row, as emits and
	// emits_fields, and its envelope carries both, so a reader that copies the Legion daemon's
	// records learns from server_build_announcements which builds wrote them with an event, and
	// which fields each build added; a build of the release before this one inserts neither list,
	// and its announcement lists none, which is true of it.
	Lists BuildLists
	// Agreed, when set, runs in the announcing transaction of every pass that holds announceLock
	// and finds every live process serving one stamped commit that is Commit (announce), before
	// the announcement such a pass inserts, and whether or not it inserts one: at the moment the
	// fleet first agrees on this build, and again at each later pass while it still does. What it
	// writes in tx commits with the agreement the pass read, or not at all: an error rolls the
	// whole transaction back, the announcement with it. An error that names a lock it found held
	// (heldOutside) is waited for outside any transaction, and the pass announces again, up to
	// agreedAttempts times; after any other error the next pass tries again. It answers
	// what to run once the transaction has committed (nil for nothing), such as handing the events
	// it appended to the broker. cmd/dispatch sets it to the delivery-rank cutover
	// (api.DeliveryRankCutover), so this package imports no part of the API server.
	Agreed func(ctx context.Context, tx pgx.Tx) (committed func(), err error)
}

// Announcer announces the fleet's build (Run) and remembers the latest announcement's commit
// (FleetCommit) for /healthz.
type Announcer struct {
	deps  Deps
	fleet atomic.Pointer[string]
	// clock is what each publish's bound (defaultPublishTimeout) is armed on and what Run's due
	// times and its timer run on: clock.Real() (New), or the clocktest.Fake a test of this
	// package moves.
	clock clock.Clock
	// settled is whether the last whole pass decided and left nothing to retry, and cutoff the
	// database time that pass read the live processes by: a heartbeat at or before it had lapsed.
	// Run's passes alone read and write them.
	settled bool
	cutoff  time.Time
}

// New returns an Announcer over deps; nothing runs until Run.
func New(deps Deps) *Announcer {
	return &Announcer{deps: deps, clock: clock.Real()}
}

// FleetCommit is the commit of the latest announcement as of this process's last pass, nil when
// there is none yet, or before the first pass has read one. It is nil on a nil Announcer.
func (a *Announcer) FleetCommit() *string {
	if a == nil {
		return nil
	}
	return a.fleet.Load()
}

// Run passes at once, then at each change of the registry's members (processes.MembershipChannel)
// and at each announcement inserted (AnnouncedChannel), and at the due time a pass asks for, until
// ctx ends. Each whole pass (pass) announces the fleet's build when the live processes agree on
// one the latest announcement does not name, then publishes every announcement not yet published.
// The listener hub signals both wakes after each LISTEN too (pglisten.Hub.Wake), so a change whose
// notification reached no process while the hub had no connection still earns a pass.
//
// A process that dies without deregistering leaves its row, and no notification says when its
// heartbeat lapses (processes.LiveWindow) and it stops counting as live. So a whole pass arms the
// next pass at the earliest lapse of a live process's heartbeat, and that pass asks, in one read of
// the index of heartbeat_at, whether a heartbeat the whole pass read live has lapsed since (lapsed):
// it runs the whole pass where one has, and arms the next lapse where none has. While nothing
// changes the announcer's cost is that one read a lapse, and nothing while no process is live.
func (a *Announcer) Run(ctx context.Context) {
	duty.RunWoken(ctx, a.loop(ctx, a.wake(ctx)))
}

func (a *Announcer) wake(ctx context.Context) <-chan struct{} {
	return duty.MergeWakes(ctx, a.deps.MembershipWake, a.deps.AnnouncedWake)
}

// loop is Run's woken loop on wake, so a test runs it on a wake it signals itself, and reads its
// waits. A pass runs whole (pass) at the first pass, where a wake came since the pass before, and
// where that pass left something to retry; otherwise it is a pass at a lapse, which runs whole
// only where a heartbeat lapsed or its read failed. The goroutine that tells a wake apart
// (duty.FlagOnWake) ends with ctx.
func (a *Announcer) loop(ctx context.Context, wake <-chan struct{}) duty.WokenLoop {
	var notified atomic.Bool
	woken := duty.FlagOnWake(ctx, wake, &notified)
	return duty.WokenLoop{Wake: woken, Clock: a.clock, Pass: func(ctx context.Context) time.Time {
		if notified.Swap(false) || !a.settled {
			return a.pass(ctx)
		}
		lapsed, next, err := a.lapsed(ctx)
		if err != nil || lapsed {
			return a.pass(ctx)
		}
		return next
	}}
}

// agreedAttempts is how many times a pass announces where Deps.Agreed found a lock held, waiting
// for that lock outside any transaction between attempts (heldOutside).
const agreedAttempts = 3

// heldOutside is an error of Deps.Agreed that names a lock another transaction held where the hook
// tried it: the hook waits for nothing inside the announcing transaction, and WaitOutside waits for
// that lock with no transaction of the pass open.
type heldOutside interface {
	WaitOutside(ctx context.Context) error
}

// pass is one whole pass of Run, and answers when Run passes again with no wake: announceRetry
// from now where its announce failed, where its announce or its publish found another process
// holding announceLock, or where an announcement this process could publish is still unpublished
// because its bus is down or its publish failed; else, or sooner, the earliest lapse of a live
// process's heartbeat, as announce read it; and no time where neither is due. A process with no
// publisher retries no publish: every process is woken by the announcement's insert, and one whose
// bus answers publishes it.
func (a *Announcer) pass(ctx context.Context) time.Time {
	read, err := a.announce(ctx)
	for attempt := 1; attempt < agreedAttempts && err != nil && ctx.Err() == nil; attempt++ {
		var held heldOutside
		if !errors.As(err, &held) {
			break
		}
		if err = a.waitOutside(ctx, held); err != nil {
			break
		}
		read, err = a.announce(ctx)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch: announce the server fleet's build; the pass retries", "error", err)
	}
	retry := err != nil || !read.decided
	// A fleet with nothing to publish costs no publishing transaction. A pass whose announce
	// failed cannot tell, so it tries.
	if (read.unpublished || err != nil) && a.deps.Publisher != nil {
		if !a.deps.Publisher.Connected() {
			retry = true
		} else if held, err := a.publish(ctx); err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: publish the server fleet's build; the pass retries", "error", err)
			}
			retry = true
		} else if !held {
			retry = true
		}
	}
	a.settled, a.cutoff = !retry, read.cutoff
	if ctx.Err() != nil {
		return time.Time{}
	}
	next := read.lapse
	if retry {
		if again := a.clock.Now().Add(announceRetry); next.IsZero() || again.Before(next) {
			next = again
		}
	}
	return next
}

// waitOutside waits for the lock held names, for at most statementTimeout, as one announcing
// transaction would have.
func (a *Announcer) waitOutside(ctx context.Context, held heldOutside) error {
	ctx, cancel := context.WithTimeout(ctx, statementTimeout)
	defer cancel()
	if err := held.WaitOutside(ctx); err != nil {
		return fmt.Errorf("wait outside the announcing transaction for a lock the fleet's agreement found held: %w", err)
	}
	return nil
}

// lapseRead is the one statement of a pass at a lapse: whether a heartbeat later than the cutoff
// the last whole pass read the live processes by ($1) has lapsed since, the database's now(), and
// the earliest heartbeat of a live process. Each is a range of server_processes_heartbeat_at
// (migration 20261222175310_server_processes_heartbeat_at), whatever else the registry holds.
const lapseRead = `
	select exists (select from server_processes
			where heartbeat_at > $1 and heartbeat_at <= now() - make_interval(secs => $2)),
		now(),
		(select min(heartbeat_at) from server_processes where heartbeat_at > now() - make_interval(secs => $2))`

// lapsed is a pass at a lapse (lapseRead): whether a process the last whole pass read live has
// lapsed since, and when the earliest heartbeat of a live process lapses (lapseAt).
func (a *Announcer) lapsed(ctx context.Context) (bool, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, statementTimeout)
	defer cancel()
	var lapsed bool
	var now time.Time
	var earliest *time.Time
	if err := a.deps.Pool.QueryRow(ctx, lapseRead, a.cutoff, processes.LiveWindow.Seconds()).Scan(&lapsed, &now, &earliest); err != nil {
		return false, time.Time{}, fmt.Errorf("read whether a live server process's heartbeat lapsed: %w", err)
	}
	return lapsed, a.lapseAt(now, earliest), nil
}

// lapseAt is when, on a.clock, the heartbeat earliest lapses, read at now on the database's clock:
// the database's time left until it, from a.clock's now, as every due time read on the database's
// clock is turned into one of the loop's; the zero time where earliest is nil, no process live.
func (a *Announcer) lapseAt(now time.Time, earliest *time.Time) time.Time {
	if earliest == nil {
		return time.Time{}
	}
	return a.clock.Now().Add(earliest.Add(processes.LiveWindow).Sub(now))
}

// announced is what a whole pass's announce read.
type announced struct {
	// decided is whether the pass held announceLock, and so read the live processes and decided.
	decided bool
	// unpublished is whether an announcement awaits publishing: one the pass inserted, or one its
	// read found unpublished, which a pass that missed the lock learns as well.
	unpublished bool
	// cutoff is the database's now() less processes.LiveWindow, which the live processes the pass
	// decided on heartbeated after.
	cutoff time.Time
	// lapse is when, on the loop's clock, the earliest heartbeat of a live process lapses (lapseAt).
	lapse time.Time
}

// announce reads, in one statement (passRead), the latest announcement, whether any is
// unpublished, the database's now() and the earliest heartbeat of a live process, and, holding
// announceLock, inserts a new announcement when every live process serves one non-empty commit
// that is this process's own and that the latest does not name: a fleet that serves two builds is
// mid-roll, a fleet any of whose processes carries no stamp has no build to name, and a fleet still
// on the announced build has nothing new to say. The commit must be this process's own because the
// row carries the relation kinds this build writes as tuples: a process whose heartbeat lapsed is
// no live process, so the fleet can agree on a commit it does not serve, and its row would name
// that commit with another build's kinds. A rollback to a build announced before is a change too,
// and is announced again under a new seq. Without the lock it decides nothing. A pass that holds
// the lock and finds the fleet agreeing on this process's own commit runs Deps.Agreed in the same
// transaction first, whether or not the latest announcement names that commit, and runs what it
// answers once the transaction has committed. FleetCommit is updated, and a pass that decided logs
// fleetRead, once the transaction has committed.
func (a *Announcer) announce(ctx context.Context) (announced, error) {
	ctx, cancel := context.WithTimeout(ctx, statementTimeout)
	defer cancel()
	tx, err := a.deps.Pool.Begin(ctx)
	if err != nil {
		return announced{}, err
	}
	// A no-op once the transaction has committed.
	defer func() { _ = tx.Rollback(context.Background()) }()
	var read announced
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, announceLock).Scan(&read.decided); err != nil {
		return announced{}, err
	}
	var latest *string
	var now time.Time
	var earliest *time.Time
	if err := tx.QueryRow(ctx, passRead, processes.LiveWindow.Seconds()).Scan(&latest, &read.unpublished, &now, &earliest); err != nil {
		return announced{}, fmt.Errorf("read the announcements and the earliest live heartbeat: %w", err)
	}
	var live []processes.Process
	var commit string
	var committed func()
	if read.decided {
		if live, err = processes.Live(ctx, tx); err != nil {
			return announced{}, err
		}
		var agreed bool
		commit, agreed = servedByEvery(live)
		if agreed && commit == a.deps.Commit {
			if a.deps.Agreed != nil {
				if committed, err = a.deps.Agreed(ctx, tx); err != nil {
					return announced{}, fmt.Errorf("act on every live server process serving %s: %w", commit, err)
				}
			}
			if latest == nil || *latest != commit {
				var seq int64
				if err := tx.QueryRow(ctx, `insert into server_build_announcements (commit, tuple_kinds, emits, emits_fields) values ($1, $2, $3, $4) returning seq`,
					commit, a.deps.TupleKinds(), a.deps.Lists.Emits, a.deps.Lists.EmitsFields).Scan(&seq); err != nil {
					return announced{}, fmt.Errorf("insert the announcement of %s: %w", commit, err)
				}
				slog.Info("dispatch: every live server process serves one build; announced it", "commit", commit, "seq", seq, "processes", len(live))
				latest, read.unpublished = &commit, true
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return announced{}, err
	}
	if committed != nil {
		committed()
	}
	a.fleet.Store(latest)
	if read.decided {
		slog.Info(fleetRead, "at", now.UTC().Format(time.RFC3339Nano), "processes", len(live), "commit", commit)
	}
	read.cutoff = now.Add(-processes.LiveWindow)
	read.lapse = a.lapseAt(now, earliest)
	return read, nil
}

// passRead is a whole pass's read: the commit of the announcement with the highest seq, through the
// primary key; whether any announcement is unpublished, through the partial index of the
// unpublished rows (migration 20261222175303_build_announcements_unpublished), since one row a
// release is added and none is deleted; the database's now(); and the earliest heartbeat of a live
// process, through server_processes_heartbeat_at (migration
// 20261222175310_server_processes_heartbeat_at).
const passRead = `
	select (select commit from server_build_announcements order by seq desc limit 1),
		exists (select from server_build_announcements where published_at is null),
		now(),
		(select min(heartbeat_at) from server_processes where heartbeat_at > now() - make_interval(secs => $1))`

// servedByEvery is the commit every live process serves, and whether there is one: at least one
// process is live, and each serves the same non-empty commit.
func servedByEvery(live []processes.Process) (string, bool) {
	if len(live) == 0 || live[0].Commit == "" {
		return "", false
	}
	for _, p := range live[1:] {
		if p.Commit != live[0].Commit {
			return "", false
		}
	}
	return live[0].Commit, true
}

// pending is an announcement not yet published.
type pending struct {
	seq         int64
	commit      string
	announcedAt time.Time
	lists       BuildLists
}

// publish publishes every announcement whose published_at is null, oldest first, and sets
// published_at on each one the stream acknowledges, holding announceLock so one process publishes
// at a time, and reports whether it held the lock. Its caller holds a publisher that reports a
// connection. It does nothing when another process holds the lock. The first publish that fails
// ends the pass, so announcements reach the stream in their order; the acknowledged ones before it
// are kept. A publish that landed but whose acknowledgement or whose published_at was lost is
// published again by a later pass, and the stream, which keys a Dispatch envelope by its dedupe
// key, stores it once.
//
// It holds one connection of the shared pool for the pass and the lock on that connection's
// session, and opens no transaction across a publish: the read of the unpublished announcements
// and each published_at are statements of their own, each its own implicit transaction, so a
// publish that waits out its bound holds the connection and the lock but no transaction. The lock
// is given back through duty.FreeSessionLock, which closes the connection out of the pool where
// Postgres does not answer that the unlock freed it; a try that fails may have been granted
// before its error arrived, so it is given back the same way.
func (a *Announcer) publish(ctx context.Context) (held bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, publishPassTimeout)
	defer cancel()
	conn, err := a.deps.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	// The pass holds this connection until it returns, so the pool refuses it a second one
	// (poolguard.ErrNestedAcquire).
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	giveBack := func() error {
		if err := duty.FreeSessionLock(conn, unlockAnnouncement, announceLock); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			return fmt.Errorf("give back the announcement lock: %w", err)
		}
		return nil
	}
	var locked bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, announceLock).Scan(&locked); err != nil {
		return false, errors.Join(err, giveBack())
	}
	if !locked {
		conn.Release()
		return false, nil
	}
	defer func() { err = errors.Join(err, giveBack()) }()
	rows, err := conn.Query(ctx, `
		select seq, commit, announced_at, emits, emits_fields from server_build_announcements
		where published_at is null
		order by seq`)
	if err != nil {
		return true, fmt.Errorf("read the unpublished announcements: %w", err)
	}
	unpublished, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pending, error) {
		var p pending
		err := row.Scan(&p.seq, &p.commit, &p.announcedAt, &p.lists.Emits, &p.lists.EmitsFields)
		return p, err
	})
	if err != nil {
		return true, fmt.Errorf("read the unpublished announcements: %w", err)
	}
	for _, p := range unpublished {
		item, err := Envelope(p.commit, p.seq, p.announcedAt, p.lists)
		if err != nil {
			return true, err
		}
		publishCtx, cancelPublish := a.clock.WithTimeout(ctx, defaultPublishTimeout)
		duplicate, err := a.deps.Publisher.PublishReportingDuplicateWithin(publishCtx, item)
		cancelPublish()
		if err != nil {
			return true, fmt.Errorf("publish %s: %w", item.EventID, err)
		}
		if _, err := conn.Exec(ctx, `update server_build_announcements set published_at = now() where seq = $1`, p.seq); err != nil {
			return true, fmt.Errorf("record %s published: %w", item.EventID, err)
		}
		slog.Info("dispatch: published the server fleet's build", "commit", p.commit, "seq", p.seq, "event_id", item.EventID, "duplicate", duplicate)
	}
	return true, nil
}

// Envelope is the server.started envelope of announcement seq, which found every live process
// serving commit at announcedAt, whose build says lists: its event
// id, source event id and dedupe key dispatch-server-started-<commit>-<seq>, source dispatch,
// topic Subject, issued at announcedAt, the summary `dispatch serves <sha7> on every server
// process`, the event id as its trace id (as the outbox's envelopes carry theirs), and Payload as
// JSON text. Every field is a function of the announcement's row, so every process builds the
// same envelope for it, and a second publish is the same message the stream already holds. Every
// field the daemon's envelope check requires is set; Validate holds it to the contract.
func Envelope(commit string, seq int64, announcedAt time.Time, lists BuildLists) (contracts.Envelope, error) {
	announcedAt = announcedAt.UTC().Truncate(time.Second)
	payload, err := json.Marshal(Payload{Commit: commit, StartedAt: announcedAt, BuildLists: lists})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode server.started payload: %w", err)
	}
	eventID := fmt.Sprintf("dispatch-server-started-%s-%d", commit, seq)
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         Source,
		SourceEventID:  eventID,
		Topic:          Subject,
		DedupeKey:      eventID,
		IssuedAt:       announcedAt.UnixMilli(),
		PayloadSummary: "dispatch serves " + shortCommit(commit) + " on every server process",
		Payload:        string(payload),
		TraceID:        eventID,
	}
	if err := item.Validate(); err != nil {
		return contracts.Envelope{}, err
	}
	return item, nil
}

// shortCommit is the first seven characters of a commit sha, or the whole of a shorter string.
func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
