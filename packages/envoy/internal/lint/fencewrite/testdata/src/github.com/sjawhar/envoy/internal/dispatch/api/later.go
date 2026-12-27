package api

import (
	"context"
	"net/http"
)

// laterClock keeps the function its AfterFunc is handed.
type laterClock interface {
	AfterFunc(f func(ctx context.Context) error)
}

// fakeLaterClock is laterClock's one implementation: its AfterFunc stores f in the field fire
// runs.
type fakeLaterClock struct {
	f func(ctx context.Context) error
}

func (k *fakeLaterClock) AfterFunc(f func(ctx context.Context) error) { k.f = f }

func (k *fakeLaterClock) fire(ctx context.Context) { _ = k.f(ctx) }

// laterFake is the clock postLater fires.
var laterFake = &fakeLaterClock{}

// startLater runs at startup, which no route reaches. It hands writeLater to the interface's
// AfterFunc, and a call of an interface method fills no implementation's field, so fire's call
// runs nothing the rule follows and writeLater's write is not reported.
func (s *server) startLater(clock laterClock) {
	clock.AfterFunc(s.writeLater)
}

// postLater fires the clock, whose field only startLater's call hands a function.
func (s *server) postLater(w http.ResponseWriter, r *http.Request) {
	laterFake.fire(r.Context())
}

func (s *server) writeLater(ctx context.Context) error {
	return s.pool.Exec(ctx, "insert into later_writes (id) values ($1)")
}
