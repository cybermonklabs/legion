package roleservice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

const writeTries = 5

const laterUnreadable = time.Minute

var errContended = errors.New("another write of the lease came first each time")

// Options are what an engine has beside its stores. The engines of one process share their Signals, since a
// registry would write a second set beside the first and each engine would clean up by itself, and their
// Charge, which takes one send off the limit of a session or says how long the session has to wait. A nil
// Charge is no limit. PassEvery is the time from one pass of Run to the next, a minute if it is zero.
type Options struct {
	Now     func() time.Time
	Logger  *slog.Logger
	Signals *Signals
	Charge  func(session string) (wait time.Duration)

	PassEvery time.Duration
}

// Engine answers calls from the stores of one connection. Any number of engines can work on the same
// stores at one time.
type Engine struct {
	stores  Stores
	now     func() time.Time
	logger  *slog.Logger
	signals *Signals
	charge  func(session string) time.Duration
	groups  *groups
	mail    *rolemailbox.Box
	wake    wakeSecret
	passed  atomic.Pointer[rolelease.Passes]

	passEvery time.Duration
}

// New is an engine on these stores.
func New(stores Stores, options Options) *Engine {
	return &Engine{
		stores: stores, now: options.Now, logger: options.Logger, signals: options.Signals, charge: options.Charge,
		groups: newGroups(stores.Groups, options.Now),
		mail:   newMail(stores, options),

		passEvery: cmp.Or(options.PassEvery, passEvery),
	}
}

type facts struct {
	rolelease.Facts
	lease, key uint64
}

type keyRead int

const (
	keyIfWanted keyRead = iota
	keyAfterLease
	keyBeforeLease
)

func (e *Engine) read(ctx context.Context, group Group, role rolelease.Role, key keyRead) (f facts, err error) {
	if key == keyBeforeLease {
		if f.Key, f.key, err = e.suspendedRole(ctx, role); err != nil {
			return facts{}, err
		}
	}
	lease, revision, err := e.lease(ctx, role)
	if err != nil {
		return facts{}, err
	}
	f.Lease, f.LeasesLostAt, f.lease = lease, group.LeasesLostAt, revision
	if key == keyAfterLease || key == keyIfWanted && lease.None() {
		if f.Key, f.key, err = e.suspendedRole(ctx, role); err != nil {
			return facts{}, err
		}
	}
	if !lease.None() && f.Key != nil && f.Key.Epoch > lease.Epoch {
		if f.Lease, f.lease, err = e.lease(ctx, role); err != nil {
			return facts{}, err
		}
	}
	if holder := f.Named(); holder != nil {
		f.Mark = rolelease.Mark{Stands: rolelease.No}
		if holder.Owner != "" {
			f.Mark = e.mark(ctx, markOf(*holder))
		}
		f.Presence = e.presence(ctx, role, *holder)
	}
	f.Now = e.now()
	if key == keyIfWanted && !lease.None() && f.WantsKey() {
		if f.Key, f.key, err = e.suspendedRole(ctx, role); err != nil {
			return facts{}, err
		}
	}
	return f, nil
}

// The note of the passes is asked for first, so that an engine that stood still in between does not judge an old
// presence by a newer note.
func (e *Engine) presence(ctx context.Context, role rolelease.Role, holder rolelease.Holder) rolelease.Presence {
	passes := e.passes(ctx)
	presence, err := e.stores.Presence.Read(ctx, holder.Session, holder.Process)
	if err != nil {
		e.logger.WarnContext(ctx, "a presence cannot be read", "role", role.Key(), "session", holder.Session, "error", err)
		return rolelease.Presence{}
	}
	presence.WriterAway = presence.WriterAway || !passes.Unbroken(e.now())
	return presence
}

func (e *Engine) passes(ctx context.Context) rolelease.Passes {
	if passed := e.passed.Load(); passed != nil && passed.Unbroken(e.now()) {
		return *passed
	}
	noted, _, err := e.notedPasses(ctx)
	if err != nil {
		e.logger.WarnContext(ctx, "nobody knows whether the minute passes ran, so no session counts as away", "error", err)
	}
	return noted
}

func (e *Engine) public(ctx context.Context) rolelease.Public {
	said := map[string]rolelease.Answer{}
	return func(project string) rolelease.Answer {
		answer, asked := said[project]
		if !asked {
			answer = e.stores.Projects.Public(ctx, project)
			said[project] = answer
		}
		return answer
	}
}

func (e *Engine) later(ctx context.Context, call, role string, err error) uint64 {
	if !errors.Is(err, ErrListenerServes) && !errors.Is(err, errMoving) {
		e.logger.ErrorContext(ctx, "role call not decided", "call", call, "role", role, "error", err)
	}
	wait := rolelease.RetryAfter
	if errors.Is(err, rolelease.ErrNoRole) {
		wait = laterUnreadable
	}
	return uint64(wait.Milliseconds())
}
