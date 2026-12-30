//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The job reads again how the database ranks where that read failed, later after each failure, and
// then joins: a process whose first read failed is not without joins until it starts again. While it
// does not know, it says so at each failure and reports nothing.
//
// Negative control: a job that ends at the first failure never comes to its wait.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the job.
func TestTheSearchIndexCompactionReadsTheRankingAgainAfterAFailure(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t}
	failures := 2
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunSearchIndexCompactionWhereRankedForTest(ctx, fake, func(context.Context) (bool, error) {
			if failures > 0 {
				failures--
				return false, errors.New("the database is away")
			}
			return true, nil
		}, onePass{compactor})
	}()
	var last time.Time
	for _, wait := range []string{"the wait after the first failure", "the wait after the second failure"} {
		next := fake.AwaitArmedWhere(t, wait, func(armed []time.Time) bool { return len(armed) == 1 && armed[0].After(last) })[0]
		if len(compactionLines(records, api.SearchIndexReportedLineForTest)) != 0 {
			t.Errorf("at %s the job has reported the indexes, before it knows that the database has any", wait)
		}
		last = next
		fake.Set(next)
	}
	fake.AwaitArmedWhere(t, "the waits of the passes and of the report", func(armed []time.Time) bool { return len(armed) == 2 })
	stop()
	testwait.Receive(t, "the job to end with its context", done)
	if failed := compactionLines(records, api.SearchIndexCompactionRankingLineForTest); len(failed) != 2 || failed[0]["level"] != "ERROR" {
		t.Errorf("two failed reads say %v, want an ERROR line each", failed)
	}
	if reported := compactionLines(records, api.SearchIndexReportedLineForTest); len(reported) != 1 {
		t.Errorf("once the database answers the job reports %v, want one whole report", reported)
	}
}

// onePass serves a report beside the passes, whose reads the scripted compactor counts without a lock.
type onePass struct{ *scriptedCompactor }

func (c onePass) SearchIndexLevels(context.Context) ([]store.SearchIndexLevels, error) {
	return []store.SearchIndexLevels{{Index: "first", Levels: []int32{0, 1, 0, 0, 0, 0, 0, 0}}}, nil
}

type levelsReads struct {
	levels []store.SearchIndexLevels
	err    error
}

type scriptedLevels struct {
	t     *testing.T
	reads []levelsReads
}

func (s *scriptedLevels) SearchIndexLevels(context.Context) ([]store.SearchIndexLevels, error) {
	if len(s.reads) == 0 {
		s.t.Error("the report reads the indexes once more than it has rounds")
		return nil, errors.New("no further read")
	}
	read := s.reads[0]
	s.reads = s.reads[1:]
	return read.levels, read.err
}

// Each round of the report has a line for each index that stands, with its small and its large
// segments and whether each of the two is over its limit, and then one line that says that it is
// whole. A round that could not read the indexes says that alone, and the next one comes all the same.
//
// Negative controls: a limit that counts as over makes the line of the second index a warning; a
// report that ends at a failed read has no third round.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the report.
func TestTheSearchIndexReportCountsTheSegmentsOfEachIndex(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Unix(0, 0))
	whole := []store.SearchIndexLevels{
		{Index: "usual", Levels: []int32{3, 7, 2, 4, 0, 0, 0, 0}},
		{Index: "at both limits", Levels: []int32{100, 9, 9, 4, 1, 0, 0, 0}},
		{Index: "not built yet"},
		{Index: "small", Levels: []int32{101, 0, 0, 0, 0, 0, 0, 0}},
		{Index: "large", Levels: []int32{0, 0, 0, 5, 1, 0, 0, 0}},
	}
	indexes := &scriptedLevels{t: t, reads: []levelsReads{{levels: whole}, {err: errors.New("the database is away")}, {levels: whole[:1]}}}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunSearchIndexReportForTest(ctx, fake, indexes)
	}()
	for round := range 3 {
		next := fake.AwaitArmedWhere(t, "the wait after a round", func(armed []time.Time) bool { return len(armed) == 1 && armed[0].After(fake.Now()) })[0]
		if ahead := next.Sub(fake.Now()); ahead != api.SearchIndexReportIntervalForTest {
			t.Errorf("after round %d the report waits %s, want %s", round+1, ahead, api.SearchIndexReportIntervalForTest)
		}
		if round < 2 {
			fake.Set(next)
		}
	}
	stop()
	testwait.Receive(t, "the report to end with its context", done)

	type line struct{ level, index, small, overSmall, large, overLarge string }
	want := []line{
		{"INFO", "usual", "3", "false", "4", "false"},
		{"INFO", "at both limits", "100", "false", "5", "false"},
		{"WARN", "small", "101", "true", "0", "false"},
		{"WARN", "large", "0", "false", "6", "true"},
		{"INFO", "usual", "3", "false", "4", "false"},
	}
	got := compactionLines(records, api.SearchIndexReportLineForTest)
	if len(got) != len(want) {
		t.Fatalf("the rounds say %v of the indexes, want %d lines", got, len(want))
	}
	for n, l := range got {
		if read := (line{l["level"], l["index"], l["small"], l["over_small"], l["large"], l["over_large"]}); read != want[n] {
			t.Errorf("line %d says %+v, want %+v", n+1, read, want[n])
		}
	}
	if done := compactionLines(records, api.SearchIndexReportedLineForTest); len(done) != 2 || done[0]["indexes"] != "4" || done[1]["indexes"] != "1" {
		t.Errorf("the whole rounds say %v, want one line of 4 indexes and one of 1", done)
	}
	if failed := compactionLines(records, api.SearchIndexReportFailedLineForTest); len(failed) != 1 || failed[0]["level"] != "ERROR" {
		t.Errorf("the round that could not read says %v, want one ERROR line", failed)
	}
}

type busyCompactor struct {
	onePass
	began, end chan struct{}
}

func (c busyCompactor) SearchIndexOwesJoin(context.Context, string) (bool, error) { return true, nil }

func (c busyCompactor) CompactSearchIndex(context.Context, string) (store.SearchIndexStep, error) {
	close(c.began)
	<-c.end
	return store.SearchIndexStep{}, store.ErrSearchIndexStepHeld
}

// While one step keeps the pass of a process busy, its report goes on.
//
// Negative control: a report that the pass itself writes comes no second time.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the report.
func TestTheSearchIndexReportGoesOnBesideALongStep(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Unix(0, 0))
	compactor := busyCompactor{onePass: onePass{&scriptedCompactor{t: t}}, began: make(chan struct{}), end: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunSearchIndexCompactionWhereRankedForTest(ctx, fake, func(context.Context) (bool, error) { return true, nil }, compactor)
	}()
	testwait.Receive(t, "the step to begin", compactor.began)
	for range 2 {
		fake.Set(fake.AwaitArmedWhere(t, "the report's wait beside the step", func(armed []time.Time) bool { return len(armed) == 1 && armed[0].After(fake.Now()) })[0])
	}
	testwait.Eventually(t, "the third report beside the step", func() bool {
		return len(compactionLines(records, api.SearchIndexReportedLineForTest)) == 3
	})
	stop()
	close(compactor.end)
	testwait.Receive(t, "the job to end with its context", done)
}
