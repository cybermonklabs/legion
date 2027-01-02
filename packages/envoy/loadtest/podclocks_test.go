package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func clockTestTime() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func clockTestIdentity(name, uid, container string, restarts int) podClockIdentity {
	return podClockIdentity{Namespace: "copy-test", Pod: name, UID: uid, ContainerID: container,
		RestartCount: restarts, StartedAt: clockTestTime().Add(-time.Hour)}
}

func clockTestSample(phase string, identity podClockIdentity, offset, width time.Duration) podClockSample {
	before := clockTestTime().Add(-time.Minute)
	if phase == "end" {
		before = clockTestTime().Add(2 * time.Minute)
	}
	return podClockSample{Phase: phase, PGBefore: before, PodTime: before.Add(width / 2).Add(-offset),
		PGAfter: before.Add(width), ElapsedNS: int64(width), Verified: &identity}
}

func clockTestRecord() podClockRecord {
	a := clockTestIdentity("api-a", "uid-a", "containerd://a", 0)
	b := clockTestIdentity("worker-a", "uid-b", "containerd://b", 0)
	return podClockRecord{Schema: 1, Namespace: "copy-test", StartResourceVersion: "100", EndResourceVersion: "200",
		WatchComplete: true, Start: []podClockIdentity{a, b}, End: []podClockIdentity{a, b},
		Pods: []podClockPod{
			{Identity: a, Samples: []podClockSample{clockTestSample("start", a, -100*time.Millisecond, 10*time.Millisecond), clockTestSample("end", a, -100*time.Millisecond, 10*time.Millisecond)}},
			{Identity: b, Samples: []podClockSample{clockTestSample("start", b, 200*time.Millisecond, 20*time.Millisecond), clockTestSample("end", b, 200*time.Millisecond, 20*time.Millisecond)}},
		}}
}

func TestPodClockBracketKeepsOffsetSignsAndFullRoundTripError(t *testing.T) {
	identity := clockTestIdentity("api-a", "uid-a", "containerd://a", 0)
	for _, offset := range []time.Duration{-250 * time.Millisecond, 250 * time.Millisecond} {
		sample := clockTestSample("start", identity, offset, 20*time.Millisecond)
		got, err := sample.bounds(identity)
		if err != nil || math.Abs(got.OffsetMS-durationMs(offset)) > 1e-9 || math.Abs(got.ErrorMS-20.001) > 1e-9 {
			t.Fatalf("offset %v: bounds %+v, %v; want PG-minus-pod offset %g ms and full RTT plus PG resolution", offset, got, err, durationMs(offset))
		}
	}
}

func TestPodClockProbeRejectsAReplacementDuringExecAndKeepsRawTimes(t *testing.T) {
	identity := clockTestIdentity("api-a", "uid-a", "containerd://a", 0)
	replacement := clockTestIdentity("api-a", "uid-a", "containerd://b", 1)
	now := clockTestTime()
	reads := 0
	sample := takePodClockSample(context.Background(), "start", identity, func(context.Context) (time.Time, error) {
		reads++
		return now.Add(time.Duration(reads) * time.Millisecond), nil
	}, func(context.Context, podClockIdentity) (time.Time, error) {
		return now, nil
	}, func(context.Context, podClockIdentity) (podClockIdentity, error) {
		return replacement, nil
	})
	if sample.PGBefore.IsZero() || sample.PodTime.IsZero() || sample.PGAfter.IsZero() || sample.Verified == nil || *sample.Verified != replacement {
		t.Fatalf("replacement lost raw evidence: %+v", sample)
	}
	if _, err := sample.bounds(identity); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("replacement clock was assigned to old container: %+v, %v", sample, err)
	}
	failed := takePodClockSample(context.Background(), "start", identity, func(context.Context) (time.Time, error) {
		return time.Time{}, errors.New("clock unavailable")
	}, nil, nil)
	if failed.Error == "" || !failed.PodTime.IsZero() {
		t.Fatalf("failed PG read produced pod evidence: %+v", failed)
	}
}

func TestPodClockWorstUnderstatementIncludesBothErrors(t *testing.T) {
	record := clockTestRecord()
	got := record.reduce(reportWindow{From: clockTestTime(), To: clockTestTime().Add(time.Minute)})
	if got.Unmeasured != "" || got.WorstUnderstatementMS == nil || *got.WorstUnderstatementMS < 330 || *got.WorstUnderstatementMS > 330.003 {
		t.Fatalf("reduced %+v; want 300 ms offset span plus both full bracket errors", got)
	}
	if got.OffsetSpanMS == nil || *got.OffsetSpanMS != 300 {
		t.Fatalf("nominal offset span: %+v, want 300 ms", got)
	}
}

func TestPodClockCoverageRequiresEveryContainerAndBothEdges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*podClockRecord)
	}{
		{"no end sample", func(r *podClockRecord) { r.Pods[1].Samples = r.Pods[1].Samples[:1] }},
		{"failed watch", func(r *podClockRecord) { r.WatchComplete = false }},
		{"no initial census", func(r *podClockRecord) { r.StartResourceVersion = "" }},
		{"no final census", func(r *podClockRecord) { r.End = nil }},
		{"UID replacement", func(r *podClockRecord) { r.End[0].UID = "replacement" }},
		{"container restart", func(r *podClockRecord) { r.End[0].ContainerID = "containerd://replacement"; r.End[0].RestartCount++ }},
		{"missing container id", func(r *podClockRecord) { r.Pods[0].Identity.ContainerID = "" }},
		{"sample after opening", func(r *podClockRecord) { r.Pods[0].Samples[0].PGAfter = clockTestTime().Add(time.Second) }},
		{"unobserved short lived pod", func(r *podClockRecord) {
			id := clockTestIdentity("api-b", "uid-c", "containerd://c", 0)
			r.Observed = append(r.Observed, id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := clockTestRecord()
			tc.change(&r)
			got := r.reduce(reportWindow{From: clockTestTime(), To: clockTestTime().Add(time.Minute)})
			if got.Unmeasured == "" || got.WorstUnderstatementMS != nil {
				t.Fatalf("incomplete evidence produced a bound: %+v", got)
			}
		})
	}
	old := clockTestIdentity("api-a", "uid-a", "containerd://a", 0)
	newID := clockTestIdentity("api-a", "uid-a", "containerd://new", 1)
	r := clockTestRecord()
	r.Observed = []podClockIdentity{newID}
	r.Pods = append(r.Pods, podClockPod{Identity: newID, Samples: []podClockSample{
		clockTestSample("discovered", newID, 0, time.Millisecond), clockTestSample("end", newID, 0, time.Millisecond),
	}})
	r.End[0] = newID
	got := r.reduce(reportWindow{From: clockTestTime(), To: clockTestTime().Add(time.Minute)})
	if got.Unmeasured != "" || len(got.Pods) != 3 || got.Pods[0].Identity != old {
		t.Fatalf("measured replacement must retain both identities: %+v", got)
	}
}

func TestSharedBurstAddsClockBoundToBothRawDurations(t *testing.T) {
	clock := podClockReduction{WorstUnderstatementMS: clockF(80.0), OffsetSpanMS: clockF(10.0)}
	got := sharedBurstOf(clock, clockF(0.95), clockF(0.94), "", "")
	if got.State != measureFail || got.AdjustedBusP99S == nil || math.Abs(*got.AdjustedBusP99S-1.03) > 1e-9 ||
		got.AdjustedLastEventS == nil || math.Abs(*got.AdjustedLastEventS-1.02) > 1e-9 || !got.UncertaintyChangesVerdict ||
		*got.RawBusP99S != 0.95 || *got.RawLastEventS != 0.94 {
		t.Fatalf("shared burst: %+v; want both adjusted, raw kept and uncertainty decision retained", got)
	}
	for _, missing := range []string{"clock", "bus", "last event"} {
		c, bus, last := clock, clockF(0.1), clockF(0.1)
		if missing == "clock" {
			c.Unmeasured = "missing pod"
			c.WorstUnderstatementMS = nil
		}
		if missing == "bus" {
			bus = nil
		}
		if missing == "last event" {
			last = nil
		}
		if got := sharedBurstOf(c, bus, last, "", ""); got.State != measureUnmeasured {
			t.Fatalf("missing %s can establish a result: %+v", missing, got)
		}
	}
	if got := sharedBurstOf(clock, clockF(0.1), clockF(0.2), "", ""); got.State != measurePass {
		t.Fatalf("complete adjusted values below one second: %+v", got)
	}
}

func TestPodClockCommandRequiresItsCopyAndControlFiles(t *testing.T) {
	for _, args := range [][]string{nil, {"-namespace", "copy-test"}, {"-namespace", "copy-test", "-selector", "run=test", "-pg-file", "/missing"}} {
		if err := runPodClocks(args); err == nil {
			t.Fatalf("runPodClocks(%q) accepted missing inputs", args)
		}
	}
}

func TestPodClockCollectorKeepsRawExecEvidenceAndFailsClosedOnWatchLoss(t *testing.T) {
	for _, watchFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete watch", true: "failed watch"}[watchFails], func(t *testing.T) {
			dir := t.TempDir()
			pod := `{"metadata":{"namespace":"copy-test","name":"api-a","uid":"uid-a"},"spec":{"containers":[{"name":"envoy-dispatch"}]},"status":{"containerStatuses":[{"name":"envoy-dispatch","containerID":"containerd://a","restartCount":0,"state":{"running":{"startedAt":"2026-12-29T11:00:00Z"}}}]}}`
			if err := os.WriteFile(filepath.Join(dir, "pod.json"), []byte(pod), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "list.json"), []byte(`{"metadata":{"resourceVersion":"100"},"items":[`+pod+`]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
printf '%s\n' "$*" >>"$CLOCK_TEST_DIR/calls"
case " $* " in
  *" --watch-only "*)
    if [ "$CLOCK_TEST_WATCH_FAIL" = yes ]; then exit 1; fi
    while :; do sleep 0.05; done ;;
  *" get pods "*) cat "$CLOCK_TEST_DIR/list.json" ;;
  *" get pod "*) cat "$CLOCK_TEST_DIR/pod.json" ;;
  *" exec "*) printf '%s\n' 1798545600.000000000 ;;
  *) exit 2 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CLOCK_TEST_DIR", dir)
			t.Setenv("CLOCK_TEST_WATCH_FAIL", "no")
			if watchFails {
				t.Setenv("CLOCK_TEST_WATCH_FAIL", "yes")
			}
			ready, stop, out := filepath.Join(dir, "ready"), filepath.Join(dir, "stop"), filepath.Join(dir, podClocksFile)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
						if _, err := os.Stat(ready); err == nil {
							_ = os.WriteFile(stop, nil, 0o600)
							return
						}
					}
				}
			}()
			now := clockTestTime()
			o := podClockObserver{namespace: "copy-test", selector: "run=test,role=dispatch", out: out,
				known: map[podClockIdentity]int{}, record: podClockRecord{Schema: 1, Namespace: "copy-test"},
				readPG: func(context.Context) (time.Time, error) { now = now.Add(time.Millisecond); return now, nil }}
			if err := collectPodClocks(ctx, &o, ready, stop); err != nil {
				t.Fatal(err)
			}
			<-stopped
			var record podClockRecord
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if record.WatchComplete == watchFails || len(record.Pods) != 1 || len(record.Pods[0].Samples) != 2*pgClockReads ||
				len(record.Start) != 1 || len(record.End) != 1 || record.Pods[0].Samples[0].Verified == nil ||
				record.Pods[0].Samples[0].PGBefore.IsZero() || record.Pods[0].Samples[0].PodTime.IsZero() || record.Pods[0].Samples[0].PGAfter.IsZero() {
				t.Fatalf("collector lost coverage status or raw samples: %s", raw)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || !strings.Contains(string(calls), "--resource-version=100") ||
				!strings.Contains(string(calls), "exec api-a -c envoy-dispatch -- date -u +%s.%N") {
				t.Fatalf("collector did not use actual pod clocks and list resourceVersion: %s, %v", calls, err)
			}
		})
	}
}

func TestPodClockReportRetainsEveryRawAttempt(t *testing.T) {
	clock := clockTestRecord()
	in := judgeInput{Measured: reportWindow{From: clockTestTime(), To: clockTestTime().Add(time.Minute)},
		Window: windowSeries{Delta: map[string]float64{}}, PodClocks: &clock}
	got := sharedBurstForInput(in)
	if got == nil || got.State != measureUnmeasured || got.RawClocks == nil || !reflect.DeepEqual(*got.RawClocks, clock) {
		t.Fatalf("missing burst durations lost raw clocks or established a pass: %+v", got)
	}
	var b strings.Builder
	renderSharedBurstMarkdown(&b, got)
	for _, text := range []string{"Shared burst clock evidence", "live.bus p99", "pass last event", "UID", "containerd://a", "Unmeasured"} {
		if !strings.Contains(b.String(), text) {
			t.Fatalf("report lacks %q: %s", text, b.String())
		}
	}
}

func clockF(v float64) *float64 { return &v }
