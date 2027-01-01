//go:build testhooks

package access_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func planSightOnce(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "a plan of each statement that its connection keeps, with the joins as they are written", `do $$ begin
		execute format('alter database %I set plan_cache_mode = force_generic_plan', current_database());
		execute format('alter database %I set join_collapse_limit = 1', current_database());
		execute format('alter database %I set from_collapse_limit = 1', current_database());
	end $$`)
	tour.Database.Pool.Reset()
}

type sightTurn struct {
	http.Handler
	taken sync.Mutex
}

func (s *sightTurn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.apart(func() { s.Handler.ServeHTTP(w, r) })
}

func (s *sightTurn) apart(work func()) {
	s.taken.Unlock()
	defer s.taken.Lock()
	work()
}

func (p sightPlanter) sideBySide(lanes ...func(p sightPlanter)) {
	p.t.Helper()
	kept, ended := make([]map[string][]string, len(lanes)), 0
	p.turn.apart(func() {
		var running sync.WaitGroup
		for at, lane := range lanes {
			own := p
			own.lane = map[string][]string{}
			kept[at] = own.lane
			running.Go(func() {
				p.turn.taken.Lock()
				defer p.turn.taken.Unlock()
				lane(own)
				ended++
			})
		}
		running.Wait()
	})
	if ended != len(lanes) {
		p.t.FailNow()
	}
	for _, lane := range kept {
		for kind, ids := range lane {
			p.keep(kind, ids...)
		}
	}
}

func (p sightPlanter) settled(documents ...string) {
	p.t.Helper()
	p.turn.apart(func() { testserver.AwaitSettled(p.t, p.tour.Database, documents...) })
}

func (p sightPlanter) delivered() {
	p.t.Helper()
	p.turn.apart(func() { testserver.AwaitBackgroundWrites(p.t, p.tour.Served) })
}
