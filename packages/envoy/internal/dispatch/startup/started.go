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
)

const Subject = "notifications.dispatch.server.started"

const Source = "dispatch"

const AnnouncedChannel = "dispatch_build_announced"

const fleetRead = "dispatch: read whether every live server process serves one build"

type Payload struct {
	Commit    string    `json:"commit"`
	StartedAt time.Time `json:"started_at"`
	BuildLists
}

type BuildLists struct {
	Emits       []string `json:"emits,omitzero"`
	EmitsFields []string `json:"emits_fields,omitzero"`
}

const announceRetry = 5 * time.Second

const statementTimeout = 3 * time.Second

const defaultPublishTimeout = 10 * time.Second

const publishPassTimeout = 30 * time.Second

const announceLock int64 = 0x44414E4E4F554E43

type Publisher interface {
	Connected() bool
	PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error)
}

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

type Announcer struct {
	deps    Deps
	fleet   atomic.Pointer[string]
	clock   clock.Clock
	settled bool
	cutoff  time.Time
}

func New(deps Deps) *Announcer {
	return &Announcer{deps: deps, clock: clock.Real()}
}

func (a *Announcer) FleetCommit() *string {
	if a == nil {
		return nil
	}
	return a.fleet.Load()
}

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
	tx, err := a.deps.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, announceLock).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		return false, nil
	}
	rows, err := tx.Query(ctx, `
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
		if _, err := tx.Exec(ctx, `update server_build_announcements set published_at = now() where seq = $1`, p.seq); err != nil {
			failed = fmt.Errorf("record %s published: %w", item.EventID, err)
			break
		}
		slog.Info("dispatch: published the server fleet's build", "commit", p.commit, "seq", p.seq, "event_id", item.EventID, "duplicate", duplicate)
	}
	if err := tx.Commit(ctx); err != nil {
		return true, errors.Join(failed, err)
	}
	return true, failed
}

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
