//go:build natslive

package service_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/deployread"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestTheDeployReadKeepsARecordedHealthyRun(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	records := fanouttest.StartProjectRecords(t)
	records.Set(project, "public", 1)
	w.dispatchURL = records.URL
	if err := os.WriteFile(w.tokenFile, []byte(fanouttest.ProjectRecordsToken), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func(member int, holder string, before func(*testnats.Proxy)) *replica {
		opts := w.options(holder)
		opts.Clock = captureIntervalClock{Clock: clock.Real()}
		return w.startWith(t, member, opts, before)
	}
	var held *testnats.Withheld
	a := start(0, "capture-a", func(proxy *testnats.Proxy) {
		held = proxy.Withhold("$KV."+topology.FanoutStateBucket+".owner.1", "")
	})
	t.Cleanup(func() {
		if err := a.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain replica A while its competing acquisition stays held: %v", err)
		}
		held.Drop()
	})
	testwait.Receive(t, "replica A's held acquisition of partition one", held.Held())
	testwait.Until(t, "replica A to own partition zero", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, len(owned) == 1 && owned[0] == 0
	})
	b := start(1, "capture-b", nil)
	testwait.Until(t, "replica B to own partition one", func() ([]uint32, bool) {
		owned := b.Owned()
		return owned, len(owned) == 1 && owned[0] == 1
	})
	for _, r := range []*replica{a, b} {
		r.awaitHealth(t, "both service replicas to serve", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)
	}
	client := store.StorageClient(a.conn)
	status, err := client.StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil || status.ServerTime.IsZero() {
		t.Fatalf("read the apply's actual server time: %+v, %v", status, err)
	}
	appliedAt := status.ServerTime
	initial := w.store(t, "notifications.team.capture")
	for p := range uint32(2) {
		w.awaitCheckpoint(t, p, initial)
	}
	clk := clocktest.New(appliedAt)
	type result struct {
		records deployread.Records
		err     error
	}
	done := make(chan result, 1)
	go func() {
		r, err := deployread.Read(testnats.Context(t), deployread.Stack{Client: client, Partitions: 2, Clock: clk}, appliedAt)
		done <- result{r, err}
	}()
	firstDue := appliedAt.Add(10 * time.Minute)
	clk.AwaitArmedAt(t, "the deploy read's first scheduled reading", firstDue)
	clk.Set(firstDue)
	secondDue := appliedAt.Add(15 * time.Minute)
	clk.AwaitArmedAt(t, "the first server reading to finish before progressing the source", secondDue)
	beforePass := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.AuthorityPassSubject)
	progressed := w.store(t, "notifications.team.capture")
	for p := range uint32(2) {
		w.awaitCheckpoint(t, p, progressed)
	}
	testwait.Until(t, "another service-written authority pass between the readings", func() (uint64, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
		return msg.Sequence, err == nil && msg.Sequence > beforePass.Sequence
	})
	clk.Set(secondDue)
	captured := testwait.Receive(t, "the actual service capture", done)
	if captured.err != nil {
		t.Fatal(captured.err)
	}
	raw := captured.records
	if !raw.Readings[1].At.After(raw.Readings[0].At) || raw.Readings[1].LastSeq <= raw.Readings[0].LastSeq {
		t.Fatalf("the actual server readings did not progress: %+v", raw.Readings)
	}
	for p := range uint32(2) {
		first, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](raw.Readings[0].Checkpoints[p])
		if err != nil {
			t.Fatal(err)
		}
		second, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](raw.Readings[1].Checkpoints[p])
		if err != nil || second.SourceStreamID != first.SourceStreamID || second.SourceSeq <= first.SourceSeq || second.SourceSeq < progressed {
			t.Fatalf("partition %d did not progress between actual readings: %+v -> %+v, %v", p, first, second, err)
		}
	}
	if len(raw.Passes) < 2 || !raw.Passes[len(raw.Passes)-1].Time.After(raw.Readings[0].At) {
		t.Fatalf("the capture has no pass progress between actual readings: %+v", raw.Passes)
	}
	dir := t.TempDir()
	if root := os.Getenv("ENVOY_FANOUT_TEST_CAPTURE_DIR"); root != "" {
		dir = filepath.Join(root, "healthy")
	}
	if err := raw.Write(dir); err != nil {
		t.Fatal(err)
	}
	replayed, err := deployread.ReadRecords(dir)
	if err != nil || !reflect.DeepEqual(replayed, raw) {
		t.Fatalf("the actual capture did not round trip: %v", err)
	}
	window, err := replayed.Window()
	if err != nil {
		t.Fatal(err)
	}
	for p, owner := range window.Owners {
		want := []string{"capture-a", "capture-b"}[p]
		if owner == nil || owner.Holder != want || owner.Phase != listenerwire.FanoutPhaseActive {
			t.Fatalf("partition %d has owner %+v; want active %s", p, owner, want)
		}
	}
	verdict := deployread.Decide(window)
	t.Logf("actual capture %s; server readings %s -> %s; readiness sequence %d stored %s; verdict %+v", dir, raw.Readings[0].At.Format(time.RFC3339Nano), raw.Readings[1].At.Format(time.RFC3339Nano), raw.Readiness.Seq, raw.Readiness.Time.Format(time.RFC3339Nano), verdict)
	if verdict.Outcome != deployread.Keep || len(verdict.Reasons) != 0 {
		t.Fatalf("actual two-replica capture must keep the apply: %+v", verdict)
	}
	if raw.Readiness.Seq == 0 || raw.Readiness.Time.IsZero() || len(raw.Readiness.Data) == 0 {
		t.Fatal("the capture kept the apply without service-written readiness")
	}
	stored := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, fanouttest.StateSubject("readiness"))
	if stored.Sequence == raw.Readiness.Seq && (!stored.Time.Equal(raw.Readiness.Time) || !bytes.Equal(stored.Data, raw.Readiness.Data)) {
		t.Fatal("readiness metadata differs from its actual server record")
	}
}

type captureIntervalClock struct{ clock.Clock }

func (c captureIntervalClock) NewTimerAt(at time.Time) clock.Timer {
	wait := time.Until(at)
	timer := captureIntervalTimer{accelerated: wait > time.Minute && wait < 6*time.Minute}
	timer.Timer = c.Clock.NewTimer(timer.wait(wait))
	return timer
}

func (c captureIntervalClock) NewTimer(d time.Duration) clock.Timer {
	timer := captureIntervalTimer{accelerated: d == 5*time.Minute}
	timer.Timer = c.Clock.NewTimer(timer.wait(d))
	return timer
}

type captureIntervalTimer struct {
	clock.Timer
	accelerated bool
}

func (t captureIntervalTimer) ResetAt(at time.Time) bool {
	return t.Timer.Reset(t.wait(time.Until(at)))
}

func (t captureIntervalTimer) Reset(d time.Duration) bool {
	return t.Timer.Reset(t.wait(d))
}

func (t captureIntervalTimer) wait(d time.Duration) time.Duration {
	if t.accelerated {
		return 100 * time.Millisecond
	}
	return d
}
