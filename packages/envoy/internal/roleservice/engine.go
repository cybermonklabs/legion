package roleservice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

const writeTries = 5

const laterUnreadable = time.Minute

// laterBeforeLeases is the wait in the answer to a session's own claim of a role that a listener serves: its
// lease is not live until the role's group has moved, which takes longer than a few seconds.
const laterBeforeLeases = time.Minute

var errContended = errors.New("another write of the lease came first each time")

// Options are what an engine has beside its stores. The engines of one process share their Signals, since a
// registry would write a second set beside the first, and their Charge, which takes one send off the limit of
// a session or says how long the session has to wait. A nil Charge is no limit. PassEvery is the time from one
// pass of Run to the next, a minute if it is zero.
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
	tidied  time.Time
	wake    wakeSecret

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

func (e *Engine) read(ctx context.Context, group Group, role rolelease.Role, endsKey bool) (facts, error) {
	lease, revision, err := e.lease(ctx, role)
	if err != nil {
		return facts{}, err
	}
	f := facts{Facts: rolelease.Facts{Lease: lease, LeasesLostAt: group.LeasesLostAt}, lease: revision}
	if endsKey || lease.None() {
		if f.Key, f.key, err = e.suspendedRole(ctx, role); err != nil {
			return facts{}, err
		}
	}
	if holder := f.Named(); holder != nil {
		if f.Mark, err = e.stores.Marks.Read(ctx, holder.Session); err != nil {
			f.Mark = rolelease.Mark{}
			e.logger.WarnContext(ctx, "a suspend mark cannot be read", "role", role.Key(), "session", holder.Session, "error", err)
		}
		if f.Presence, err = e.stores.Presence.Read(ctx, holder.Session, holder.Process); err != nil {
			f.Presence = rolelease.Presence{}
			e.logger.WarnContext(ctx, "a presence cannot be read", "role", role.Key(), "session", holder.Session, "error", err)
		}
	}
	f.Now = e.now()
	return f, nil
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
