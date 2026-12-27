package markers_test

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice/markers"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

func TestMain(m *testing.M) {
	os.Exit(testnats.Main(m))
}

func TestControlDrainResumesOnlyAfterAcknowledgedMarkerCollectionAge(t *testing.T) {
	const (
		headKey     = "ctl.7.INFRA.reviewer"
		role        = "INFRA.reviewer"
		activation  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		markerCount = 1025
	)
	conn := testnats.Connect(t, testnats.URL(t), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: "KV_" + rolelease.LeaseBucket, Subjects: []string{"$KV." + rolelease.LeaseBucket + ".>"},
		Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
		AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{"envoy_stream_id": "0123456789abcdef0123456789abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := jsstore.NewBucket(t.Context(), conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(ops ...rolelease.KeyOp) rolelease.Applied {
		t.Helper()
		applied, err := bucket.Apply(testnats.Context(t), rolelease.NewBatch(rolelease.LeaseBucket, nil, ops...))
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	liveID := strings.Repeat("f", 32)
	liveKey := headKey + "." + liveID
	liveValue, err := rolelease.EncodeControlOperation(liveKey, rolelease.ControlOperation{ID: liveID, Kind: rolelease.ControlOperationRenewal, Executor: "captured-executor"})
	if err != nil {
		t.Fatal(err)
	}
	headValue, err := rolelease.EncodeControlHead(headKey, rolelease.ControlHead{Closed: activation, Open: 1})
	if err != nil {
		t.Fatal(err)
	}
	initial := apply(rolelease.PutOp(headKey, headValue), rolelease.PutOp(liveKey, liveValue), rolelease.PutOp(rolelease.ProbeKey, []byte("preserved live key")))
	prepare := initial.Revisions[0]
	var markerKeys []string
	for start := 0; start < markerCount; start += 256 {
		var ops []rolelease.KeyOp
		for i := start; i < min(start+256, markerCount); i++ {
			key := fmt.Sprintf("%s.%032x", headKey, i+1)
			markerKeys = append(markerKeys, key)
			ops = append(ops, rolelease.DeleteOp(key, 0))
		}
		apply(ops...)
	}
	for _, key := range []string{markerKeys[0], markerKeys[len(markerKeys)-1]} {
		entry, err := bucket.GetFromLeader(testnats.Context(t), key)
		if err != nil || !entry.Deleted {
			t.Fatalf("recent operation marker %s = %+v, %v", key, entry, err)
		}
	}
	ended := map[string]bool{liveKey: true}
	refuse := func(answer rolelease.DrainAnswer) {
		t.Helper()
		state, err := rolelease.DecideDrain(7, role, activation, prepare, answer, ended, rolelease.DrainState{})
		if !errors.Is(err, rolelease.ErrDrainAnswer) || state.Complete {
			t.Fatalf("incomplete exchange authorized drain: %+v, %v", state, err)
		}
	}
	blocked := func() rolelease.DrainAnswer {
		t.Helper()
		answer, err := bucket.Drain(testnats.Context(t), 7, role)
		if err == nil || !strings.Contains(err.Error(), "413") || answer.End != nil {
			t.Fatalf("%d recent markers did not refuse one complete exchange: %+v, %v", markerCount, answer, err)
		}
		refuse(answer)
		return answer
	}
	oldAnswer := blocked()
	timer := clocktest.New(time.Now())
	counted := 0
	collector, err := markers.New(t.Context(), rolelease.LeaseBucket, 7, bucket, timer, func(name string) {
		if name != rolelease.LeaseBucket {
			t.Errorf("counted another bucket %q", name)
		}
		counted++
	})
	if err != nil {
		t.Fatal(err)
	}
	pass := func(want bool) {
		t.Helper()
		complete, err := collector.Pass(testnats.Context(t))
		if err != nil || complete != want {
			t.Fatalf("collector Pass = %t, %v, want %t", complete, err, want)
		}
	}
	preserved := func() {
		t.Helper()
		for _, row := range []struct {
			key      string
			value    []byte
			revision uint64
		}{{headKey, headValue, initial.Revisions[0]}, {liveKey, liveValue, initial.Revisions[1]}, {rolelease.ProbeKey, []byte("preserved live key"), initial.Revisions[2]}} {
			entry, err := bucket.GetFromLeader(testnats.Context(t), row.key)
			if err != nil || entry.Deleted || entry.Revision != row.revision || !slices.Equal(entry.Value, row.value) {
				t.Fatalf("collector changed protected/live key %s: %+v, %v", row.key, entry, err)
			}
		}
	}
	pass(false)
	checkpoint, err := bucket.GetFromLeader(testnats.Context(t), "markers.7")
	if err != nil || checkpoint.Revision == 0 {
		t.Fatalf("collector's own acknowledged checkpoint = %+v, %v", checkpoint, err)
	}
	for _, elapsed := range []time.Duration{60 * time.Second, 39 * time.Second} {
		timer.Advance(elapsed)
		pass(false)
		info, err := stream.Info(testnats.Context(t))
		if err != nil || info.State.Msgs != markerCount+4 || counted != 0 {
			t.Fatalf("collector purged before its own checkpoint was 100 seconds old: %+v, counted %d, %v", info, counted, err)
		}
		blocked()
		refuse(oldAnswer)
		preserved()
	}
	timer.Advance(time.Second)
	pass(true)
	if counted != 1 {
		t.Fatalf("completed collection passes = %d, want 1", counted)
	}
	info, err := stream.Info(testnats.Context(t))
	if err != nil || info.State.Msgs != 4 {
		t.Fatalf("eligible operation markers remain after acknowledged collection: %+v, %v", info, err)
	}
	for _, key := range []string{markerKeys[0], markerKeys[len(markerKeys)-1]} {
		absent, err := bucket.Absent(testnats.Context(t), key)
		if err != nil || !absent {
			t.Fatalf("collected marker %s is still stored: absent %t, %v", key, absent, err)
		}
	}
	preserved()
	refuse(oldAnswer)
	fresh, err := bucket.Drain(testnats.Context(t), 7, role)
	if err != nil || fresh.End == nil || fresh.End.Pending != 0 || len(fresh.Messages) != 2 || fresh.Messages[0].Entry.Key != headKey || fresh.Messages[1].Entry.Key != liveKey {
		t.Fatalf("fresh drain after real collection = %+v, %v", fresh, err)
	}
	live, err := rolelease.DecideDrain(7, role, activation, prepare, fresh, nil, rolelease.DrainState{})
	if err != nil || live.Complete {
		t.Fatalf("collection ended a live executor: %+v, %v", live, err)
	}
	complete, err := rolelease.DecideDrain(7, role, activation, prepare, fresh, ended, live)
	if err != nil || !complete.Complete || len(complete.Remaining) != 1 || complete.Remaining[0].Key != liveKey || complete.Remaining[0].Revision != initial.Revisions[1] {
		t.Fatalf("fresh complete exchange with actual ended evidence = %+v, %v", complete, err)
	}
}
