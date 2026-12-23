package main

import (
	"context"
	"io"
	"log"
	"math/rand/v2"
	"testing"
	"time"
)

// TestSocketJitterRepeatsNoScheduleDraws: under one -rng-seed, each live socket's reconnect
// jitter draws on a stream no schedule of the step draws. Socket 1's jitter repeats none of the
// numbers the event schedule draws, nor socket 2's those of the request schedule, as they did
// when socket i drew stream i.
func TestSocketJitterRepeatsNoScheduleDraws(t *testing.T) {
	t.Parallel()
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
		mix: mix, loopMix: mix, routes: routes, human: 0.1, rngSeed: 5, seedPath: "/loadtest/seed.json"}
	st := newStep(cfg, planFixtureSeed(8), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	// Without -live the dashboard opens no socket, and it still holds the settings every socket
	// draws its jitter with.
	d := st.startDashboard(context.Background(), "", nil)
	defer d.wait()

	// A schedule's draws are taken as the step walks it (runEvents, runRequests): at each of its
	// first arrivals, the next number its stream hands the generator.
	drawn := func(stream uint64, rate float64) map[uint64]bool {
		out := map[uint64]bool{}
		openLoopPlan(st.cfg.rngSeed, stream, st.ratePlan(rate), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, _ bool) bool {
			out[r.Uint64()] = true
			return len(out) < 64
		})
		return out
	}
	p := st.pops[0]
	schedules := []struct {
		name  string
		drawn map[uint64]bool
	}{{"event schedule", drawn(p.eventStream, p.events)}, {"request schedule", drawn(p.requestStream, p.requests)}}
	for i := range 8 {
		jitter := d.sockets.jitter(i)
		repeats := make([]int, len(schedules))
		for range 256 {
			x := jitter.Uint64()
			for k, s := range schedules {
				if s.drawn[x] {
					repeats[k]++
				}
			}
		}
		for k, s := range schedules {
			if repeats[k] > 0 {
				t.Errorf("socket %d's reconnect jitter repeats %d of the %d numbers the %s draws under -rng-seed %d",
					i, repeats[k], len(s.drawn), s.name, cfg.rngSeed)
			}
		}
	}
}
