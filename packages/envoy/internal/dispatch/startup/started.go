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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const announceRetry = 5 * time.Second

const statementTimeout = 3 * time.Second

const defaultPublishTimeout = 10 * time.Second

const publishPassTimeout = 30 * time.Second

const announceLock int64 = 0x44414E4E4F554E43

// Publisher is what an Announcer publishes through: the bus client.
type Publisher interface {
	Connected() bool
	PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error)
}

// Deps is what an Announcer reads and publishes through.
type Deps struct {
	Pool                     *store.Pool
	Publisher                Publisher
	Commit                   string
	TupleKinds               func() []string
	MembershipWake           <-chan struct{}
	AnnouncedWake            <-chan struct{}
	Lists                    BuildLists
	Agreed                   func(ctx context.Context, tx pgx.Tx) (committed func(), err error)
	TestCutoverHoldDirectory string
}

// Announcer announces the fleet's build (Run) and remembers the latest announcement's commit
// (FleetCommit) for /healthz.
type Announcer struct {
	deps    Deps
	fleet   atomic.Pointer[string]
	clock   clock.Clock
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

func (a *Announcer) pass(ctx context.Context) time.Time {
	read, err := a.announce(ctx)
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch: announce the server fleet's build; the pass retries", "error", err)
	}
	retry := err != nil || !read.decided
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

const lapseRead = `
	select exists (select from server_processes
			where heartbeat_at > $1 and heartbeat_at <= now() - make_interval(secs => $2)),
		now(),
		(select min(heartbeat_at) from server_processes where heartbeat_at > now() - make_interval(secs => $2))`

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

func (a *Announcer) lapseAt(now time.Time, earliest *time.Time) time.Time {
	if earliest == nil {
		return time.Time{}
	}
	return a.clock.Now().Add(earliest.Add(processes.LiveWindow).Sub(now))
}

type announced struct {
	decided     bool
	unpublished bool
	cutoff      time.Time
	lapse       time.Time
}

func (a *Announcer) announce(ctx context.Context) (announced, error) {
	ctx, cancel := context.WithTimeout(ctx, announcementTimeout(a.deps.TestCutoverHoldDirectory))
	defer cancel()
	tx, err := a.deps.Pool.Begin(ctx)
	if err != nil {
		return announced{}, err
	}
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
	if CutoverTestHooks && committed != nil && a.deps.TestCutoverHoldDirectory != "" {
		if err := holdRankCutover(ctx, a.deps.TestCutoverHoldDirectory); err != nil {
			return announced{}, err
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

const passRead = `
	select (select commit from server_build_announcements order by seq desc limit 1),
		exists (select from server_build_announcements where published_at is null),
		now(),
		(select min(heartbeat_at) from server_processes where heartbeat_at > now() - make_interval(secs => $1))`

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

type pending struct {
	seq         int64
	commit      string
	announcedAt time.Time
	lists       BuildLists
}

func (a *Announcer) publish(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, publishPassTimeout)
	defer cancel()
	conn, err := a.deps.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, announceLock).Scan(&locked); err != nil {
		dead := conn.Hijack()
		closeCtx, cancelClose := duty.LeaseCall()
		defer cancelClose()
		_ = dead.Close(closeCtx)
		return false, err
	}
	if !locked {
		conn.Release()
		return false, nil
	}
	defer func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1)`, announceLock); err != nil {
			slog.Warn("dispatch: release the announcement publisher's lock", "error", err)
		}
	}()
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
	var failed error
	published := 0
	for _, p := range unpublished {
		item, err := Envelope(p.commit, p.seq, p.announcedAt, p.lists)
		if err != nil {
			failed = err
			break
		}
		publishCtx, cancelPublish := a.clock.WithTimeout(ctx, defaultPublishTimeout)
		duplicate, err := a.deps.Publisher.PublishReportingDuplicateWithin(publishCtx, item)
		cancelPublish()
		if err != nil {
			failed = fmt.Errorf("publish %s: %w", item.EventID, err)
			break
		}
		published++
		slog.Info("dispatch: published the server fleet's build", "commit", p.commit, "seq", p.seq, "event_id", item.EventID, "duplicate", duplicate)
	}
	if published == 0 {
		return true, failed
	}
	tx, err := store.BeginOn(ctx, conn, pgx.TxOptions{})
	if err != nil {
		return true, errors.Join(failed, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, p := range unpublished[:published] {
		if _, err := tx.Exec(ctx, `update server_build_announcements set published_at = now() where seq = $1`, p.seq); err != nil {
			return true, errors.Join(failed, fmt.Errorf("record %d published: %w", p.seq, err))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return true, errors.Join(failed, err)
	}
	return true, failed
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

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
