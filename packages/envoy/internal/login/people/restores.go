package people

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	restoreLookEvery = time.Second
	restoreLookLasts = 5 * time.Second
)

// Restores marks the login's database each time that it was restored (Store.RequireFresh). Each process
// runs one that lets no session in while the database is restored, whether or not it has Dispatch's keys.
// Of several the first one marks a restore, and to the others its mark is the newest state.
type Restores struct {
	Store Store
	Clock clock.Clock
	Log   *slog.Logger
}

// Run marks the state that it finds first, and looks each second whether the state is from before the one
// that it saw last, until ctx ends. So it marks also a database that is restored, or replaced, after it
// began. While the database cannot be read it tries again, since a restore takes the database away. Each
// mark is one line in the log, for which an operator waits before sessions may sign in again.
//
// A restore to a moment within the last second before the database went away looks like no restore.
func (r *Restores) Run(ctx context.Context) {
	var seen *time.Time
	failing := false
	for {
		looking, cancel := r.Clock.WithTimeout(ctx, restoreLookLasts)
		from, marked, err := r.Store.RequireFresh(looking, seen)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			r.Log.Warn("people: the login's database cannot be read, so a restore of it is not marked yet", "error", err)
		case marked:
			r.Log.Info("people: the login's database counts as restored, so no access list in it counts until Dispatch has answered again")
		}
		seen, failing = from, err != nil
		if r.Clock.Sleep(ctx, restoreLookEvery) != nil {
			return
		}
	}
}
