package main

import (
	"math/rand/v2"
	"testing"
	"time"
)

func countsApart(a, b mixPlanCounts) (most int, route string) {
	of := map[string]int{}
	for _, e := range a.Entries {
		of[e.Name] = e.Offered
	}
	for _, e := range b.Entries {
		if apart := max(of[e.Name]-e.Offered, e.Offered-of[e.Name]); apart > most {
			most, route = apart, e.Name
		}
	}
	return most, route
}

func TestAnHourAtItsMinutesFactorsPlansEachRouteAsOftenAsASteadyHour(t *testing.T) {
	t.Parallel()
	const byRounding = 0
	in := scheduleFixture(t)
	heavier := *in
	heavier.doc.Factors = make([]float64, len(in.doc.Factors))
	for i, f := range in.doc.Factors {
		heavier.doc.Factors[i] = 1.01 * f
	}
	for seed := uint64(1); seed <= 3; seed++ {
		s := mixTestSetup(t, mixReplayOptions{hour: "22", rate: 10, sessions: 10, rngSeed: seed})
		steady := planMix(s, time.Hour, requestStream)
		s.opt.schedule = in
		scheduled := planMix(s, time.Hour, requestStream)
		if len(steady.Entries) == 0 || len(steady.Entries) != len(scheduled.Entries) || steady.Offered < 10000 {
			t.Fatalf("seed %d plans %d requests of %d routes steadily and %d routes by the minute, want the same routes and an hour of them", seed, steady.Offered, len(steady.Entries), len(scheduled.Entries))
		}
		if most, route := countsApart(steady, scheduled); most > byRounding {
			t.Errorf("seed %d: %s is planned %d apart of a steady hour's %d requests, want at most %d", seed, route, most, steady.Offered+steady.Polls, byRounding)
		}
		s.opt.schedule = &heavier
		if most, _ := countsApart(steady, planMix(s, time.Hour, requestStream)); most <= 1 {
			t.Errorf("seed %d: factors whose mean is 1.01 plan no route more than %d apart of a steady hour's: this comparison sees no other count", seed, most)
		}
	}
}

func TestTheReplaysOwnArrivalsAreSpreadAsItsScheduleIsAndASteadyHoursAreNot(t *testing.T) {
	t.Parallel()
	in := scheduleFixture(t)
	campaign := &replaySpread{schedule: in}
	start := time.Unix(0, 0).UTC()
	hour := reportWindow{From: start, To: start.Add(time.Hour)}
	replay := func(seed uint64, aMinute float64, schedule *mixScheduleInput) *mixScheduleRecord {
		record := testReplay(in, 0, time.Hour)
		for i := range record.Minutes {
			record.Minutes[i].Offered = 0
		}
		s := &mixSetup{opt: mixReplayOptions{schedule: schedule}}
		openLoopPlan(seed, requestStream, s.mixRatePlan(aMinute/60, start, start), hour.From, hour.To, func(_ *rand.Rand, at time.Time, _ bool) bool {
			record.Minutes[at.Sub(start)/time.Minute].Offered++
			return true
		})
		return record
	}
	for aMinute, seeds := range map[float64]uint64{500: 200, in.doc.Mean: 5} {
		for seed := uint64(1); seed <= seeds; seed++ {
			if why := campaign.difference(replay(seed, aMinute, in), hour, copySourceDump); why != "" {
				t.Errorf("seed %d at %.0f requests a minute: a replay of the campaign's schedule is refused: %s", seed, aMinute, why)
			}
		}
	}
	for seed := uint64(1); seed <= 5; seed++ {
		if why := campaign.difference(replay(seed, in.doc.Mean, nil), hour, copySourceDump); why == "" {
			t.Errorf("seed %d: a steady hour is taken for the campaign's schedule", seed)
		}
	}
}
