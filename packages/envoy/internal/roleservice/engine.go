package roleservice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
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

	// StopWait is how long a call may wait for the end of a stop of its group. Without one, it waits for none.
	StopWait time.Duration
}

// Engine answers calls from one Stores, and writes to none of them once Stands says no. Any number of engines can work
// on the same stores at one time.
type Engine struct {
	stores  Stores
	now     func() time.Time
	logger  *slog.Logger
	signals *Signals
	charge  func(session string) time.Duration
	groups  *kept[Groups]
	clock   *kept[time.Time]
	mail    *rolemailbox.Box
	wake    wakeSecret

	mailCutoffs sync.Map

	passEvery time.Duration
	stopWait  time.Duration
}

// New is an engine on these stores.
func New(stores Stores, options Options) *Engine {
	stores = whileTheyStand(stores)
	return &Engine{
		stores: stores, now: options.Now, logger: options.Logger, signals: options.Signals, charge: options.Charge,
		groups: keptGroups(stores, options.Now),
		clock:  keptTime(stores.LeasesTime, options.Now),
		mail:   newMail(stores, options),

		passEvery: cmp.Or(options.PassEvery, passEvery),
		stopWait:  options.StopWait,
	}
}

func (e *Engine) read(ctx context.Context, act rolelease.Act, group Group, role rolelease.Role) (rolelease.Facts, uint64, sight, error) {
	lease, record, err := e.lease(ctx, role)
	if err != nil {
		return rolelease.Facts{}, 0, sight{}, err
	}
	seen, err := e.goesOnByLease(ctx, act, role, group)
	if err != nil {
		return rolelease.Facts{}, 0, sight{}, err
	}
	return e.factsOn(ctx, seen.group, lease, record), record.Revision, seen, nil
}

func (e *Engine) facts(ctx context.Context, group Group, role rolelease.Role) (rolelease.Facts, uint64, error) {
	lease, record, err := e.lease(ctx, role)
	if err != nil {
		return rolelease.Facts{}, 0, err
	}
	return e.factsOn(ctx, group, lease, record), record.Revision, nil
}

func (e *Engine) factsOn(ctx context.Context, group Group, lease rolelease.Lease, record Record) rolelease.Facts {
	var err error
	f := rolelease.Facts{Lease: lease, LeasesLostAt: rolelease.Latest(group.LeasesLostAt, record.LostAt), RestoredAt: group.RestoredAt}
	if holder := lease.Holder; holder != nil {
		if f.Presence, err = e.stores.Presence.Read(ctx, holder.Session, holder.Process); err != nil {
			f.Presence = rolelease.Presence{}
			e.logger.WarnContext(ctx, "a presence cannot be read", "role", lease.Role.Key(), "session", holder.Session, "error", err)
		}
	}
	f.Now = e.now()
	return f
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
	if !errors.Is(err, ErrListenerServes) && !errors.Is(err, errMoving) && !errors.Is(err, ErrAway) {
		e.logger.ErrorContext(ctx, "role call not decided", "call", call, "role", role, "error", err)
	}
	wait := rolelease.RetryAfter
	if errors.Is(err, rolelease.ErrNoRole) {
		wait = laterUnreadable
	}
	return uint64(wait.Milliseconds())
}
