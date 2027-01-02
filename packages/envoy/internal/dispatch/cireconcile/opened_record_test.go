package cireconcile

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheRecordOfAnOpenedCommitAnswersForItsCIUpToTheOpening(t *testing.T) {
	t.Parallel()
	const repo, sha, suite = "acme/widgets", "1111111111111111111111111111111111111111", 900
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	began := start.Add(time.Hour)
	opening := began.Add(time.Hour)
	run := func(at time.Time) cieventstest.Run {
		return cieventstest.Run{Repo: repo, SHA: sha, Name: "unit", ID: 101, SuiteID: suite, Conclusion: "success", StartedAt: at}
	}
	ended := func(event string, at time.Time) cieventstest.Suite {
		return cieventstest.Suite{Repo: repo, SHA: sha, ID: suite, Count: 1, Event: event, StartedAt: at}
	}
	for _, row := range []struct {
		name           string
		runs           []cieventstest.Run
		suites         []cieventstest.Suite
		behindSince    time.Time
		opening        time.Time
		reopened       bool
		holds, predate bool
	}{
		{name: "nothing known", opening: opening, predate: true},
		{name: "a suite with no end", runs: []cieventstest.Run{run(began)}, opening: opening, holds: true, predate: true},
		{name: "a suite that counts two runs", runs: []cieventstest.Run{run(began)}, opening: opening, predate: false,
			suites: []cieventstest.Suite{{Repo: repo, SHA: sha, ID: suite, Count: 2, Event: "push", StartedAt: began}}},
		{name: "a push after the start", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("push", began)}, opening: opening, holds: true},
		{name: "a reopening long after a push", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("push", began)}, opening: start.AddDate(0, 1, 0), reopened: true, holds: true},
		{name: "no push", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("pull_request", began)}, opening: opening, holds: true, predate: true},
		{name: "no push, 8 days after the start", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("pull_request", began)}, opening: start.AddDate(0, 0, 8), holds: true},
		{name: "no push, reopened 8 days after the start", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("pull_request", began)}, opening: start.AddDate(0, 0, 8), reopened: true, holds: true, predate: true},
		{name: "the lane is behind the opening", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("push", began)}, opening: opening, behindSince: opening.Add(-time.Second)},
		{name: "the lane is behind, and a run since the opening is applied", runs: []cieventstest.Run{run(opening)}, suites: []cieventstest.Suite{ended("push", opening)}, opening: opening, behindSince: opening.Add(-time.Second), holds: true},
		{name: "the lane is behind from after the opening", runs: []cieventstest.Run{run(began)}, suites: []cieventstest.Suite{ended("push", began)}, opening: opening, behindSince: opening.Add(time.Second), holds: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := storetest.Open(t).Pool, t.Context()
			writer := cieventstest.New(t, pool)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`update ci_lane_controls set recorded_at = $1`, start)
			if !row.behindSince.IsZero() {
				exec(`insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, behind_since)
					values ($1, 0, 1, now(), now(), $2)`, bus.DispatchCICopiesPosition, row.behindSince)
			}
			writer.Runs(row.runs...)
			for _, suite := range row.suites {
				writer.Suite(suite)
			}
			commit, err := cievents.ReadOpened(ctx, pool, repo, sha, row.opening)
			if err != nil {
				t.Fatal(err)
			}
			if holds := commit.HoldsEverySoFar(row.opening); holds != row.holds {
				t.Errorf("the record holds the commit's CI up to the opening: %t, want %t (its gaps are %+v)", holds, row.holds, commit.Missing)
			}
			if predates := commit.MayPredateLane(row.opening, row.reopened); predates != row.predate {
				t.Errorf("the commit may be older than the lane: %t, want %t", predates, row.predate)
			}
		})
	}
}
