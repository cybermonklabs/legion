package roleservice

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

// writeTries is how often an act decides again because another write came first.
const writeTries = 5

// laterUnreadable is the wait of a caller whose request is no call about a role. It is a sign of
// releases in the wrong order, so the caller keeps its role.
const laterUnreadable = time.Minute

var errContended = errors.New("another write of the lease came first each time")

// Options are what an engine has beside its stores.
type Options struct {
	Now    func() time.Time
	Logger *slog.Logger
	// Signals are made once in a process, since a registry would write a second set beside the first.
	Signals *Signals
	// Charge takes one send off the limit of a session, or says how long the session has to wait for the
	// next one. Every engine of a process has the same one. It is nil for no limit.
	Charge func(session string) (wait time.Duration)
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
	// tidied is when the last hourly clean-up ran. The pass alone uses it.
	tidied time.Time
	wake   wakeSecret
}

// New is an engine on these stores.
func New(stores Stores, options Options) *Engine {
	return &Engine{
		stores: stores, now: options.Now, logger: options.Logger, signals: options.Signals, charge: options.Charge,
		groups: newGroups(stores.Groups, options.Now),
		mail:   newMail(stores, options),
	}
}

// facts are what a decision about a role needs, with the revisions of the lease and of the key.
type facts struct {
	rolelease.Facts
	lease, key uint64
}

// read collects the facts of a role. The key of a suspended role is read where it stands for a lease,
// and for an act that ends the key. A presence or a mark that cannot be read stays unknown, since only
// the rules know whether anything rests on it.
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
	return func(project string) rolelease.Answer { return e.stores.Projects.Public(ctx, project) }
}

// later is the wait in the answer of a call that is not decided. The other side of a group answers so
// all day, which is no fault.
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
