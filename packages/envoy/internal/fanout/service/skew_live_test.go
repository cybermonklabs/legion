//go:build natslive

package service_test

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestAReplicaPastTheSkewBoundHandsItsPartitionsToAReplicaWhoseClockHolds(t *testing.T) {
	t.Run("release-and-hysteresis", testSkewReleaseAndHysteresis)
	t.Run("delayed-liveness-delete", testSkewBlocksReadinessDuringRelease)
}

func skewOptions(w *holdWorld, holder string) service.Options {
	opts := w.options(holder)
	opts.ReadinessEvery = time.Second
	opts.CheckpointEvery = 100 * time.Millisecond
	opts.ContendEvery = time.Second
	opts.AuthorityPassEvery = time.Hour
	return opts
}

func skewGauge(t *testing.T, r *holdReplica) (float64, bool) {
	t.Helper()
	response := httptest.NewRecorder()
	r.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if value, found := strings.CutPrefix(line, "envoy_fanout_clock_skew_seconds "); found {
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("skew gauge %q is not seconds: %v", line, err)
			}
			return seconds, true
		}
	}
	return 0, false
}

func awaitSkewGauge(t *testing.T, r *holdReplica, want time.Duration) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the newest clock skew to reach the service gauge", func() (string, bool) {
		got, found := skewGauge(t, r)
		return fmt.Sprintf("%g, present=%t", got, found), found && math.Abs(got-want.Seconds()) < 1 || time.Since(started) >= 4*time.Second
	})
	if got, found := skewGauge(t, r); !found || math.Abs(got-want.Seconds()) >= 1 {
		t.Fatalf("clock-skew gauge is %g, present=%t; want %g seconds", got, found, want.Seconds())
	}
}

func awaitSkewOwnership(t *testing.T, r *holdReplica, want []uint32, bound time.Duration) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the skew lifecycle ownership boundary", func() ([]uint32, bool) {
		got := r.Owned()
		return got, slices.Equal(got, want) || time.Since(started) >= bound
	})
	if got := r.Owned(); !slices.Equal(got, want) {
		t.Fatalf("%s owns %v after %s; want %v", r.holder, got, bound, want)
	}
}

func awaitReadinessOwned(t *testing.T, w *holdWorld) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the shared readiness reader to report owned", func() (string, bool) {
		read, err := fanoutready.Read(testnats.Context(t), w.ops.Leader(fanouttest.StateStream), time.Now())
		return fmt.Sprintf("%+v, %v", read, err), err == nil && read.Owned || time.Since(started) >= 4*time.Second
	})
	requireSkewReadiness(t, w)
}

func requireSkewReadiness(t *testing.T, w *holdWorld) {
	t.Helper()
	read, err := fanoutready.Read(testnats.Context(t), w.ops.Leader(fanouttest.StateStream), time.Now())
	if err != nil || !read.Owned {
		t.Fatalf("shared readiness reader is %+v, %v; want owned through skew takeover", read, err)
	}
}

func awaitSkewHold(t *testing.T, logs *logtest.Recorder) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the service to observe the clock-skew hold", func() (int, bool) {
		n := len(fanouttest.ClockSkewHolds(logs.Records()))
		return n, n > 0 || time.Since(started) >= 4*time.Second
	})
	if len(fanouttest.ClockSkewHolds(logs.Records())) == 0 {
		t.Fatal("the replica observed no clock-skew hold")
	}
}

func noSkewWrites(t *testing.T, r *holdReplica) {
	t.Helper()
	for _, subject := range r.proxy.TakeSubjects(t) {
		if strings.HasPrefix(subject, native.SessionMailboxPrefix) || subject == "$KV."+topology.FanoutStateBucket+".readiness" {
			t.Fatalf("held replica submitted copy, marker or readiness write %s", subject)
		}
	}
}

func testSkewReleaseAndHysteresis(t *testing.T) {
	w := startHoldWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	var logs logtest.Recorder
	opts := skewOptions(w, "skewed")
	opts.Logger = slog.New(&logs)
	var server *fanouttest.ServerClock
	first := w.run(t, 0, opts, func(proxy *testnats.Proxy) { server = fanouttest.SkewServerClock(t, proxy) })
	defer server.Set(0)
	awaitSkewOwnership(t, first, []uint32{0, 1}, 5*time.Second)
	sid := w.sessionIn(t, "ses_skew_service", 0)
	w.register(t, sid, ctxN(1), alpha)
	w.awaitItems(t, "before the skew", sid, ctxN(1), registration)
	before := w.directMail(t, sid)
	w.awaitItems(t, "before the skew", sid, ctxN(1), registration, copyOf(before))
	awaitReadinessOwned(t, w)
	second := w.run(t, 1, skewOptions(w, "steady"), nil)
	deletes := first.proxy.RecordPublishes("$KV." + topology.FanoutLivenessBucket + ".")
	past := -(contracts.ClockSkewBound + time.Minute)
	heldAt := time.Now()
	server.Set(past)
	awaitSkewHold(t, &logs)
	awaitSkewGauge(t, first, past)
	first.proxy.TakeSubjects(t)
	direct, topic := w.directMail(t, sid), w.topic(t, alpha)
	awaitSkewOwnership(t, first, nil, 6*time.Second)
	if time.Since(heldAt) >= 7*time.Second {
		t.Fatalf("skew release took %s, not less than the liveness key's seven-second age", time.Since(heldAt))
	}
	for p := range uint32(2) {
		subject := fanouttest.LivenessSubject(store.LivenessKey(p))
		if !slices.ContainsFunc(deletes.Publishes(), func(publish testnats.Publish) bool {
			return publish.Subject == subject && strings.Contains(string(publish.Header), "KV-Operation: DEL")
		}) {
			t.Fatalf("skew release sent no explicit liveness delete for partition %d", p)
		}
	}
	awaitSkewOwnership(t, second, []uint32{0, 1}, 15*time.Second-time.Since(heldAt))
	w.awaitItems(t, "steady owner after skew takeover", sid, ctxN(1), registration, copyOf(before), copyOf(direct), copyOf(topic))
	noSkewWrites(t, first)
	requireSkewReadiness(t, w)
	server.Set(-(contracts.ClockSkewBound/2 + 10*time.Second))
	awaitSkewGauge(t, first, -(contracts.ClockSkewBound/2 + 10*time.Second))
	first.proxy.TakeSubjects(t)
	testwait.Span(t, 2100*time.Millisecond, "the hysteresis band must keep the contender out of the liveness bucket")
	for _, subject := range first.proxy.TakeSubjects(t) {
		if strings.Contains(subject, "KV_"+topology.FanoutLivenessBucket) {
			t.Fatalf("held replica read the liveness snapshot inside the hysteresis band: %s", subject)
		}
	}
	requireSkewReadiness(t, w)
	server.Set(-(contracts.ClockSkewBound/2 - 10*time.Second))
	awaitSkewGauge(t, first, -(contracts.ClockSkewBound/2 - 10*time.Second))
	started := time.Now()
	found := false
	testwait.Until(t, "the first liveness snapshot below half the skew bound", func() (bool, bool) {
		for _, subject := range first.proxy.TakeSubjects(t) {
			found = found || strings.Contains(subject, "KV_"+topology.FanoutLivenessBucket)
		}
		return found, found || time.Since(started) >= time.Second
	})
	if !found {
		t.Fatal("the replica read no liveness snapshot within one second below half the skew bound")
	}
	second.drain(t)
	awaitSkewOwnership(t, first, []uint32{0, 1}, 15*time.Second)
	for p := range uint32(2) {
		msg := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(p)))
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
		if err != nil || owner.Holder != first.holder || owner.Phase != listenerwire.FanoutPhaseActive {
			t.Fatalf("regained owner is %+v: %v", owner, err)
		}
	}
}

func testSkewBlocksReadinessDuringRelease(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	var logs logtest.Recorder
	opts := skewOptions(w, "delayed-skewed")
	opts.Logger = slog.New(&logs)
	var server *fanouttest.ServerClock
	first := w.run(t, 0, opts, func(proxy *testnats.Proxy) { server = fanouttest.SkewServerClock(t, proxy) })
	defer server.Set(0)
	awaitSkewOwnership(t, first, []uint32{0}, 5*time.Second)
	awaitReadinessOwned(t, w)
	second := w.run(t, 1, skewOptions(w, "delayed-steady"), nil)
	fanouttest.AwaitRenewal(t, w.ops, 0)
	blocked := first.proxy.Withhold(fanouttest.LivenessSubject("0"), "KV-Operation: DEL")
	defer blocked.Release()
	past := -(contracts.ClockSkewBound + time.Minute)
	started := time.Now()
	server.Set(past)
	awaitSkewHold(t, &logs)
	awaitSkewGauge(t, first, past)
	select {
	case <-blocked.Held():
	default:
		deadline := time.Now()
		testwait.Until(t, "the held liveness delete", func() (bool, bool) {
			select {
			case <-blocked.Held():
				return true, true
			default:
				return false, time.Since(deadline) >= 2*time.Second
			}
		})
	}
	select {
	case <-blocked.Held():
	default:
		t.Fatal("the held replica never sent its release's liveness delete")
	}
	first.proxy.TakeSubjects(t)
	testwait.Span(t, 2200*time.Millisecond, "two readiness intervals while partition zero's liveness delete is held")
	if time.Since(started) >= 5*time.Second {
		t.Fatalf("two held readiness intervals ended after %s, not within five seconds", time.Since(started))
	}
	noSkewWrites(t, first)
	blocked.Release()
	awaitSkewOwnership(t, second, []uint32{0}, 15*time.Second-time.Since(started))
	requireSkewReadiness(t, w)
	stream := fanouttest.StateStream
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, fanouttest.StateSubject(store.OwnerKey(0)))
	if errors.Is(err, bus.ErrNoMessage) {
		t.Fatal("takeover wrote no owner key")
	}
	if err != nil {
		t.Fatal(err)
	}
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil || owner.Holder != second.holder {
		t.Fatalf("after delayed skew release owner is %+v: %v", owner, err)
	}
}
