package main

import (
	"math"
	"testing"
)

const (
	mixFixtureFile  = "testdata/mix/mix-fixture.json"
	copyFixtureFile = "testdata/mix/copy.json"

	editAskMount       = "PATCH /api/v1/asks/{id}"
	editCommentMount   = "PATCH /api/v1/comments/{id}"
	retractResultMount = "POST /api/v1/results/{id}/retract"
)

func mixTestSetup(t *testing.T, o mixReplayOptions) *mixSetup {
	t.Helper()
	o.mixPath, o.copyPath = mixFixtureFile, copyFixtureFile
	if o.rate == 0 {
		o.rate = 1
	}
	if o.sessions == 0 {
		o.sessions = 1
	}
	if o.hour == "" {
		o.hour = mixHourDay
	}
	if o.rngSeed == 0 {
		o.rngSeed = 1
	}
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func planEntry(t *testing.T, p mixPlanCounts, name string) mixPlanEntry {
	t.Helper()
	for _, e := range p.Entries {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("the plan has no entry %q", name)
	return mixPlanEntry{}
}

func within(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func leftOutWhy(s *mixSetup, name string) string {
	for _, out := range s.leftOut {
		if out.Name == name {
			return out.Why
		}
	}
	return ""
}
