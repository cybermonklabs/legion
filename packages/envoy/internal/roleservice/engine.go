package roleservice

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const (
	// actLimit is how long an act may run after it began. A move of a group waits longer than this
	// before the other side serves.
	actLimit = 30 * time.Second
	// writeTries is how often an act decides again because another write came first.
	writeTries = 5
)

// Engine answers calls from the stores of one connection.
type Engine struct {
	stores Stores
	now    func() time.Time
	logger *slog.Logger
}

// New is an engine on these stores. Its clock is now.
func New(stores Stores, now func() time.Time, logger *slog.Logger) *Engine {
	return &Engine{stores: stores, now: now, logger: logger}
}

// facts are what a decision about a role needs, with the revisions of the lease and of the key.
type facts struct {
	rolelease.Facts
	lease, key uint64
}

// read collects the facts of a role. The key of a suspended role is read where it stands for a lease,
// and for an act that ends the key. A presence or a mark that cannot be read stays unknown, since only
// the rules know whether anything rests on it.
func (e *Engine) read(ctx context.Context, role rolelease.Role, endsKey bool) (facts, error) {
	lease, revision, err := e.lease(ctx, role)
	if err != nil {
		return facts{}, err
	}
	f := facts{Facts: rolelease.Facts{Lease: lease}, lease: revision}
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

func (e *Engine) undecided(ctx context.Context, call, role string, err error) {
	e.logger.ErrorContext(ctx, "role call not decided", "call", call, "role", role, "error", err)
}
