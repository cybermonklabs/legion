package envoyload

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// progressEvents are the values of the progress events among store's event parts, with when each
// was written.
func progressEvents(t *testing.T, store memoryStore) (at []time.Time, values []StepProgress) {
	t.Helper()
	for i := 0; ; i++ {
		data, err := store.ReadObject(context.Background(), "events-"+strconv.Itoa(i)+".jsonl", "")
		if errors.Is(err, ErrNotFound) {
			return at, values
		}
		if err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(bytes.NewReader(data))
		for lines.Scan() {
			var line struct {
				At    time.Time       `json:"at"`
				Kind  string          `json:"kind"`
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if line.Kind != "progress" {
				continue
			}
			var value StepProgress
			if err := json.Unmarshal(line.Value, &value); err != nil {
				t.Fatal(err)
			}
			at, values = append(at, line.At), append(values, value)
		}
	}
}

// The progress watch (watchProgress) ends a run once it has written no event part for its bound,
// at that bound and with the reason "no progress for <bound>", and never ends one that progresses.
// A step's preparation that starts a session each 20 seconds writes a progress event each 30
// seconds (reportProgress); one that starts a session each 9 minutes writes one within 30 seconds
// of each start, and the watch lets it run; once its starts stop, the watch ends it its bound after
// its last event. Its controls each fail it: a writePart that stamps no lastPart, a reporter that
// writes nothing, and a watch that never stops.
func TestTheProgressWatchEndsARunThatWritesNothingForItsBoundAndNoRunThatProgresses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := newMemoryStore()
		rec := startedRecorder(t, store, "progress", "pod-1", time.Now().UTC(), ExecutorLoad)
		w := newLoadWorkload(&ObserverContext{Recorder: rec}, WorkloadRuntimeOptions{})
		work, stall := context.WithCancelCause(t.Context())
		defer stall(nil)
		w.lastPart.Store(time.Now().UnixNano())
		var watch sync.WaitGroup
		watch.Go(func() { w.watchProgress(work, progressBound, stall) })
		const sessions = 20
		w.progress.begin("load", 1, sessions)
		stopReport := w.reportProgress(work, progressBound/progressReports)

		began := time.Now()
		for range 15 {
			time.Sleep(20 * time.Second)
			w.progress.started()
		}
		for range 5 {
			time.Sleep(9 * time.Minute)
			w.progress.started()
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if err := context.Cause(work); err != nil {
			t.Fatalf("the watch ended a run whose preparation started a session each 9 minutes at most: %v", err)
		}
		at, values := progressEvents(t, store)
		var fast int
		for i, written := range at {
			if written.Sub(began) <= 5*time.Minute+30*time.Second {
				fast++
				if i > 0 && written.Sub(at[i-1]) > time.Minute {
					t.Errorf("progress event %d came %s after the one before while a session started each 20 seconds, want each minute at least", i, written.Sub(at[i-1]))
				}
			}
		}
		if fast < 9 {
			t.Errorf("the 5 minutes that started a session each 20 seconds wrote %d progress events, want one each 30 seconds", fast)
		}
		if len(values) == 0 {
			t.Fatal("the preparation wrote no progress event")
		}
		last := values[len(values)-1]
		if want := (StepProgress{Phase: "load", Step: 1, Stage: stagePreparing, Sessions: sessions, Started: sessions, Operations: sessions}); last != want {
			t.Errorf("the last progress event is %+v, want %+v", last, want)
		}

		lastWrite := time.Unix(0, w.lastPart.Load())
		select {
		case <-work.Done():
		case <-time.After(2 * progressBound):
			stall(nil)
			stopReport()
			watch.Wait()
			t.Fatalf("the watch had not ended the run %s after its last event part", 2*progressBound)
		}
		ended := time.Now()
		var stuck noProgress
		if !errors.As(context.Cause(work), &stuck) || context.Cause(work).Error() != "no progress for 10m0s" || !ended.Equal(lastWrite.Add(progressBound)) {
			t.Errorf("the watch ended the run at %s with %v, want %s, its bound after its last event part, with no progress for 10m0s", ended, context.Cause(work), lastWrite.Add(progressBound))
		}
		stopReport()
		watch.Wait()
	})
}

// A load run that hangs, here in a setup hook that waits for its context, writes no event part,
// and its progress watch ends it at its bound: the attempt ends failed, with failed.json naming no
// progress for that bound, so the driver exits non-zero (RunCommand) and the launcher reads no
// complete Job from it. Its control, a runLoadExecutor that keeps the run's stall out of Failed,
// ends it incomplete, and this test fails.
func TestALoadRunThatHangsEndsFailedWithNoProgress(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.options.ProgressBound = 2 * time.Second
	run.options.SetupHooks = []NamedSetupHook{{Name: "hang", Hook: func(ctx context.Context, _ *SetupContext) error {
		<-ctx.Done()
		return context.Cause(ctx)
	}}}
	end := run.run(ctx, t, "load-hangs")
	named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
		return f.Kind == "workload" && f.Detail == "no progress for 2s"
	})
	if end.Status != StatusFailed || !named {
		t.Fatalf("status %s, failures %s; want failed, with a workload failure of no progress for 2s", end.Status, workloadRaw(end.Failures))
	}
	if names := run.store.names(); !slices.Contains(names, failedObject) || slices.Contains(names, resultsObject) {
		t.Errorf("the attempt wrote %v, want failed.json and no results.json", names)
	}
	requireStoredRecordSchema(t, run.store, failedObject)
	if slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return f.Kind == "workload" && strings.Contains(f.Detail, "canceled") }) {
		t.Errorf("the failures %s name the hang's cancellation, want the stall alone", workloadRaw(end.Failures))
	}
}
