//go:build natslive

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The service's /metrics serves every series of its inventory, each with the type and the label
// names its row gives and at least one sample from the replica's start, and no series the
// inventory does not list: the guard's unreadable subjects by stream and writer, each partition's
// restore-boundary wait, the two hold gauges under the names #9133 declares, and the two
// standing-mark series, these four with no label beyond the scrape's.
func TestEverySeriesIsRegisteredAndScraped(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run both partitions")
	inventory := []struct {
		name, kind string
		labels     []string
	}{
		{"envoy_unreadable_subject_total", "counter", []string{"stream", "writer"}},
		{"envoy_fanout_landing_wait_seconds", "gauge", []string{"partition", "wait"}},
		{"envoy_fanout_clock_skew_seconds", "gauge", nil},
		{"envoy_fanout_hub_check", "gauge", []string{"rule"}},
		{native.FanoutHoldSecondsSeries, "gauge", nil},
		{native.FanoutHoldOldestAgeSeries, "gauge", nil},
		{"envoy_fanout_standing_marks", "gauge", nil},
		{"envoy_fanout_standing_mark_oldest_age_seconds", "gauge", nil},
		{service.PartitionLagSeries, "gauge", []string{"partition"}},
		{service.WakesRefusedSeries, "counter", nil},
	}
	resp, err := http.Get(r.health.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics answered %d, %v", resp.StatusCode, err)
	}
	body := string(raw)
	served := map[string]string{}
	for line := range strings.Lines(body) {
		if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
			served[fields[2]] = fields[3]
		}
	}
	listed := map[string]bool{}
	labelName := regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="`)
	for _, row := range inventory {
		listed[row.name] = true
		if kind, ok := served[row.name]; !ok || kind != row.kind {
			t.Errorf("/metrics serves %s as %q, want a %s", row.name, kind, row.kind)
			continue
		}
		samples := samplesOf(body, row.name)
		if len(samples) == 0 {
			t.Errorf("/metrics serves no sample of %s", row.name)
		}
		for _, s := range samples {
			var names []string
			for _, m := range labelName.FindAllStringSubmatch(s.labels, -1) {
				names = append(names, m[1])
			}
			slices.Sort(names)
			if !slices.Equal(names, row.labels) {
				t.Errorf("/metrics serves %s%s, want the labels %v", row.name, s.labels, row.labels)
			}
		}
	}
	for name := range served {
		if !listed[name] {
			t.Errorf("/metrics serves %s, which the inventory does not list", name)
		}
	}
}

// A replica that serves answers healthy on both paths. Once its connections to NATS are cut it is
// degraded, /readyz 503 and /healthz 200, so a rollout that waits for readiness never counts it
// serving; once they are back it is healthy again. Once its drain has begun it is degraded again,
// with the same two answers, while the drain waits for partition 0's authority pass under way, whose
// copy the proxy holds back, and after the drain has ended.
func TestADrainingOrDisconnectedReplicaReportsDegraded(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	r.awaitHealth(t, "the serving replica to answer healthy", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	r.proxy.Cut()
	testwait.Until(t, "the replica's storage connection to lose its server", func() (natsgo.Status, bool) {
		status := r.conn.Status()
		return status, status != natsgo.CONNECTED
	})
	requireDegraded(t, r, "the cut replica")
	r.proxy.Restore()
	w.awaitOwned(t, r, "the reconnected replica to run partition 0")
	r.awaitHealth(t, "the reconnected replica to answer healthy", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	held := r.proxy.Withhold(store.ControlPassSubject, `"projects"`)
	testwait.Receive(t, "partition 0's next pass copy to be held back", held.Held())
	drained := make(chan error, 1)
	go func() { drained <- r.Drain(testnats.Context(t)) }()
	// The drain takes partition 0 from the arm once the arm's run has ended, and then waits for
	// the pass.
	testwait.Until(t, "the drain to take partition 0 from the arm", func() ([]uint32, bool) {
		owned := r.Owned()
		return owned, len(owned) == 0
	})
	requireDegraded(t, r, "the draining replica")
	select {
	case err := <-drained:
		t.Fatalf("the drain ended with %v while partition 0's pass copy was held back; want it to wait for the pass", err)
	default:
	}
	held.Release()
	if err := testwait.Receive(t, "the drain to end", drained); err != nil {
		t.Fatalf("the drain: %v", err)
	}
	requireDegraded(t, r, "the drained replica")
}

// requireDegraded fails the test unless r, which what names, answers degraded now, /healthz 200
// and /readyz 503, naming what it reports.
func requireDegraded(t *testing.T, r *replica, what string) {
	t.Helper()
	a := r.both(t)
	if a.Health.Status != listenerwire.HealthDegraded || a.Healthz != http.StatusOK || a.Readyz != http.StatusServiceUnavailable || a.Health.Error == "" {
		t.Errorf("%s answered /healthz %d and /readyz %d with %+v; want 200, 503 and degraded, naming what it reports", what, a.Healthz, a.Readyz, a.Health)
	}
}

// TestAWakeOwedAtTheSoftLimitIsKeptAcrossATakeoverAndSentOnce holds back partition 1's pulls
// until a topic for a session with no presence is stored and ENVOY_NOTIFICATIONS, which captures
// both wake lanes, is filled to its byte limit: the copy is stored, the refused wake is counted,
// and the batch whose checkpoint passes the source holds the session's wake key, owing the topic's
// followed_topic wake on INFRA's lane. The test then cuts the owner off, lifts the byte limit, and
// the replica that takes the partitions over sends the wake once, after which the key is gone.
func TestAWakeOwedAtTheSoftLimitIsKeptAcrossATakeoverAndSentOnce(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 2 * time.Second}
	w := startWakeWorldOf(t, 2, options, nil)
	sid := w.sessionIn(t, "ses_owed", 1)
	optionsOf := func(holder string) service.Options {
		opts := w.options(holder)
		opts.LivenessEvery = options.LivenessEvery()
		opts.AuthorityPassEvery = time.Hour
		return opts
	}
	var held *testnats.Withheld
	a := w.startWith(t, 0, optionsOf("replica-a"), func(proxy *testnats.Proxy) {
		held = proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+scan.Durable(1), "")
	})
	w.awaitOwned(t, a, "replica A to run both partitions")
	head := w.registerContext(t, sid, []string{project}, wakeTopic)
	src := w.store(t, wakeTopic)
	w.setNotificationsMaxBytes(t, int64(w.notificationsBytes(t)))
	held.Release()

	w.awaitCopy(t, sid, head.Ctx, src)
	w.awaitCheckpoint(t, 1, src)
	key := w.wakeKey(t, sid)
	if key == nil || key.Session != sid || len(key.Wakes) != 1 || key.Wakes[0].Project != project || key.Wakes[0].Kind != listenerwire.FanoutWakeKindFollowedTopic || key.Wakes[0].SourceSeq != src {
		t.Fatalf("the wake key of %s once the checkpoint passed %d is %+v, want one followed_topic wake of %s for %d", sid, src, key, project, src)
	}
	if n := a.wakesRefused(t); n < 1 {
		t.Fatalf("%s counts %d refused wakes while ENVOY_NOTIFICATIONS is full, want at least 1", service.WakesRefusedSeries, n)
	}
	lane := publicLane(t, project)
	if wakes := w.messagesOn(t, bus.Stream, lane); len(wakes) != 0 {
		t.Fatalf("%s holds %d wakes while ENVOY_NOTIFICATIONS is full, want none", lane, len(wakes))
	}

	a.proxy.RefuseConnects()
	a.proxy.Cut()
	b := w.start(t, 1, optionsOf("replica-b"))
	w.setNotificationsMaxBytes(t, 0)
	w.awaitOwned(t, b, "replica B to take both partitions over")
	w.awaitWakes(t, "the owed wake from the next owner", lane, 1)
	testwait.Until(t, "the session's wake key to be gone once its wake is stored", func() (*listenerwire.FanoutWake, bool) {
		key := w.wakeKey(t, sid)
		return key, key == nil
	})
	reports := w.wakeReports(t, lane)
	if len(reports) != 1 || reports[0].Kind != listenerwire.WakeKindFollowedTopic || reports[0].Session != sid || reports[0].Topic != wakeTopic {
		t.Fatalf("%s holds the wakes %+v, want one followed_topic wake naming %s and %s", lane, reports, sid, wakeTopic)
	}
	a.proxy.Restore()
	testwait.Until(t, "replica A to reconnect, so its drain at the test's end reaches NATS", func() (bool, bool) {
		return a.conn.IsConnected(), a.conn.IsConnected()
	})
}

func TestPartitionZeroPutsTheReadinessKeyEveryFiveMinutesWhileEveryPartitionIsOwned(t *testing.T) {
	t.Run("owned", testReadinessPutsEachTick)
	t.Run("late-census", testReadinessRejectsALateCensus)
	testReadinessRejectsUnowned(t)
}

func testReadinessPutsEachTick(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	opts := w.options("readiness-owner")
	opts.ReadinessEvery = 200 * time.Millisecond
	opts.AuthorityPassEvery = time.Hour
	opts.CheckpointEvery = 50 * time.Millisecond
	r := w.start(t, 0, opts)
	w.awaitOwned(t, r, "the readiness replica to own every partition")
	pulls := r.proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+scan.Durable(0), "")
	defer pulls.Release()
	testwait.Receive(t, "idle partition zero's next pull", pulls.Held())
	testwait.Span(t, 100*time.Millisecond, "settle the last source before checking idle readiness batches at a 50ms checkpoint interval")
	stream := "KV_" + topology.FanoutStateBucket
	var previous uint64
	for range 2 {
		started := time.Now()
		entry := testwait.Until(t, "partition zero's next readiness put", func() (bus.SubjectMessage, bool) {
			msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+topology.FanoutStateBucket+".readiness")
			return msg, err == nil && msg.Sequence > previous || time.Since(started) >= 3*time.Second
		})
		if entry.Sequence <= previous {
			t.Fatalf("partition zero skipped readiness tick after revision %d", previous)
		}
		previous = entry.Sequence
		var health listenerwire.Health
		if err := json.Unmarshal(entry.Data, &health); err != nil {
			t.Fatalf("decode partition zero's readiness: %v", err)
		}
		if health.Status != listenerwire.HealthHealthy || health.Service != "envoy-fanout" || health.Partitions != 2 || len(health.OwnerPhases) != 2 || health.Google != nil || health.OIDC != nil {
			t.Fatalf("readiness body is %+v; want healthy envoy-fanout with exactly two owned partitions and null google/oidc", health)
		}
		for p, slot := range health.OwnerPhases {
			owner := fanouttest.LastOn(t, w.ops.Leader(stream), stream, "$KV."+topology.FanoutStateBucket+"."+store.OwnerKey(uint32(p)))
			record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](owner.Data)
			if err != nil || slot.Slot != strconv.Itoa(p) || slot.Phase != string(record.Phase) || slot.Phase != "active" {
				t.Fatalf("readiness slot %+v does not match owner %+v: %v", slot, record, err)
			}
		}
		owned, err := fanoutready.Read(testnats.Context(t), w.ops.Leader(stream), entry.Time)
		if err != nil || !owned.Owned {
			t.Fatalf("readiness reader answered %+v, %v at the put's time; want owned", owned, err)
		}
	}
	report := testwait.Until(t, "the body-free readiness report", func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, bus.LegionWakeTopic)
		return msg, err == nil
	})
	envelope, err := listenerwire.DecodeEnvelope(report.Data)
	if err != nil {
		t.Fatalf("readiness notification is no Envoy envelope: %v; body %s", err, report.Data)
	}
	if envelope.Source != "envoy" || envelope.Topic != bus.LegionWakeTopic || envelope.EventID == "" || envelope.DedupeKey == "" {
		t.Fatalf("readiness envelope is %+v; want an identified Envoy wake notification", envelope)
	}
	var wake listenerwire.WakeReport
	if err := json.Unmarshal([]byte(envelope.Payload), &wake); err != nil || wake.Kind != "fanout_ready" || wake.Service != "envoy-fanout" || wake.Session != "" || wake.Topic != "" || wake.Role != "" || wake.Kept || wake.At == 0 {
		t.Fatalf("readiness report is %s: %+v, %v; want a body-free fanout_ready report", envelope.Payload, wake, err)
	}
}
func testReadinessRejectsALateCensus(t *testing.T) {
	w := startWorld(t, 3, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	opts := w.options("late-census")
	opts.ReadinessEvery = 100 * time.Millisecond
	opts.AuthorityPassEvery = time.Hour
	opts.CheckpointEvery = time.Hour
	opts.ContendEvery = time.Hour
	opts.LivenessEvery = time.Hour
	r := w.start(t, 0, opts)
	w.awaitOwned(t, r, "the replica to own all three partitions before delaying its census")
	t.Cleanup(func() {
		err := r.Drain(testnats.Context(t))
		if err != nil && !errors.Is(err, store.ErrLivenessLost) {
			t.Errorf("the expired owners' shutdown: %v", err)
		}
	})
	stream := "KV_" + topology.FanoutStateBucket
	subject := "$KV." + topology.FanoutStateBucket + ".readiness"
	testwait.Until(t, "the first readiness put before the delayed census", func() (uint64, bool) {
		msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
		return msg.Sequence, err == nil
	})
	census := r.proxy.Withhold(fanouttest.MessageGet(stream), fanouttest.LastRead("$KV."+topology.FanoutStateBucket+".owner.0"))
	defer census.Release()
	testwait.Receive(t, "the next census's first owner read", census.Held())
	first := r.proxy.SlowAnswers(fanouttest.MessageGet("KV_"+topology.FanoutLivenessBucket), fanouttest.LastRead("$KV."+topology.FanoutLivenessBucket+".0"), 4, 1350*time.Millisecond)
	r.proxy.SlowAnswers(fanouttest.MessageGet(stream), fanouttest.LastRead("$KV."+topology.FanoutStateBucket+".owner.1"), 4, 1350*time.Millisecond)
	r.proxy.SlowAnswers(fanouttest.MessageGet("KV_"+topology.FanoutLivenessBucket), fanouttest.LastRead("$KV."+topology.FanoutLivenessBucket+".1"), 4, 1350*time.Millisecond)
	r.proxy.SlowAnswers(fanouttest.MessageGet(stream), fanouttest.LastRead("$KV."+topology.FanoutStateBucket+".owner.2"), 4, 1350*time.Millisecond)
	r.proxy.SlowAnswers(fanouttest.MessageGet("KV_"+topology.FanoutLivenessBucket), fanouttest.LastRead("$KV."+topology.FanoutLivenessBucket+".2"), 4, 1650*time.Millisecond)
	before := fanouttest.LastOn(t, w.ops.Leader(stream), stream, subject)
	census.Release()
	testwait.Until(t, "the first delayed census liveness read", func() (int, bool) {
		n := first.Requests()
		return n, n > 0
	})
	testwait.Span(t, 9*time.Second, "each read answers within the 2s storage request wait but the census ends after the seven-second liveness age")
	after := fanouttest.LastOn(t, w.ops.Leader(stream), stream, subject)
	if after.Sequence != before.Sequence {
		t.Fatalf("readiness put at %d from a census whose liveness aged out before it ended; previous put %d", after.Sequence, before.Sequence)
	}
}

func testReadinessRejectsUnowned(t *testing.T) {
	for _, phase := range []string{"missing", "stale", "acquiring", "acquiring-old-owner", "damaged", "other-holder", "other-term"} {
		t.Run(phase, func(t *testing.T) {
			w := startWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
			opts := w.options("readiness-gate")
			opts.ReadinessEvery = 100 * time.Millisecond
			opts.ContendEvery = time.Hour
			r := w.start(t, 0, opts)
			w.awaitOwned(t, r, "the replica to own both partitions")
			expectedStop := store.ErrStateWriteRefused
			if phase == "missing" || phase == "stale" || phase == "other-holder" || phase == "other-term" {
				expectedStop = store.ErrLivenessLost
			}
			t.Cleanup(func() {
				err := r.Drain(testnats.Context(t))
				if err == nil {
					return
				}
				var stopped *store.StopError
				if (!errors.Is(err, expectedStop) && !(phase == "acquiring" && errors.Is(err, store.ErrLivenessLost))) || !errors.As(err, &stopped) || stopped.Partition != 1 {
					t.Errorf("faulted partition one's shutdown: %v; want its %v or an already-released owner", err, expectedStop)
				}
			})
			stream := "KV_" + topology.FanoutStateBucket
			subject := "$KV." + topology.FanoutStateBucket + ".readiness"
			testwait.Until(t, "an owned readiness put before the refusal", func() (uint64, bool) {
				msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
				return msg.Sequence, err == nil
			})
			held := r.proxy.Withhold("$KV."+topology.FanoutLivenessBucket+".1", "")
			defer held.Release()
			live, err := w.ops.JetStream("KV_"+topology.FanoutLivenessBucket).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "missing":
				if err := live.Delete(testnats.Context(t), "1"); err != nil {
					t.Fatal(err)
				}
			case "stale":
				start := time.Now()
				testwait.Until(t, "partition one's liveness to age out", func() (bool, bool) {
					_, err := live.Get(testnats.Context(t), "1")
					expired := errors.Is(err, jetstream.ErrKeyNotFound)
					return expired, expired || time.Since(start) >= 8*time.Second
				})
				if _, err := live.Get(testnats.Context(t), "1"); !errors.Is(err, jetstream.ErrKeyNotFound) {
					t.Fatalf("the liveness key did not age out: %v", err)
				}
			case "acquiring", "acquiring-old-owner":
				conn, proxy := w.rig.ConnectFanout(t, 1)
				fence := proxy.Withhold("notifications.envoy.fanout.owner.1", "")
				acquiring, cancel := context.WithCancel(testnats.Context(t))
				done := make(chan error, 1)
				go func() {
					_, err := store.Acquire(acquiring, conn, store.Config{Partition: 1, Holder: "acquiring"})
					done <- err
				}()
				t.Cleanup(func() {
					cancel()
					fence.Release()
					if err := testwait.Receive(t, "the canceled acquiring contender to end", done); err == nil {
						t.Error("the held acquisition unexpectedly activated")
					}
				})
				testwait.Receive(t, "the acquiring contender's fence install", fence.Held())
				if phase == "acquiring" {
					owner := fanouttest.LastOn(t, w.ops.Leader(stream), stream, "$KV."+topology.FanoutStateBucket+".owner.1")
					value, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](owner.Data)
					if err != nil || value.Phase != listenerwire.FanoutPhaseAcquiring {
						t.Fatalf("the held contender has owner %+v: %v", value, err)
					}
					body, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: value.Holder, Term: value.Term})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := live.Put(testnats.Context(t), "1", body); err != nil {
						t.Fatal(err)
					}
				}
			case "damaged":
				owner := fanouttest.LastOn(t, w.ops.Leader(stream), stream, "$KV."+topology.FanoutStateBucket+".owner.1")
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](owner.Data)
				if err != nil {
					t.Fatal(err)
				}
				value.Phase = listenerwire.FanoutPhaseDamaged
				value.Damaged = &listenerwire.FanoutDamage{Kind: listenerwire.FanoutDamageKindSkippedSequence, Stream: listenerwire.FanoutDamageStreamNotifications, StreamID: "damaged", Seq: 1}
				body, err := listenerwire.EncodeFanout(value)
				if err != nil {
					t.Fatal(err)
				}
				bucket, err := w.ops.JetStream(stream).KeyValue(testnats.Context(t), topology.FanoutStateBucket)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := bucket.Update(testnats.Context(t), "owner.1", body, owner.Sequence); err != nil {
					t.Fatal(err)
				}
			case "other-holder", "other-term":
				entry, err := live.Get(testnats.Context(t), "1")
				if err != nil {
					t.Fatal(err)
				}
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
				if err != nil {
					t.Fatal(err)
				}
				if phase == "other-holder" {
					value.Holder = "another-holder"
				} else {
					value.Term++
				}
				body, err := listenerwire.EncodeFanout(value)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := live.Update(testnats.Context(t), "1", body, entry.Revision()); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Span(t, 200*time.Millisecond, "allow the readiness tick already in progress to finish before observing two more ticks")
			before := fanouttest.LastOn(t, w.ops.Leader(stream), stream, subject)
			testwait.Span(t, 250*time.Millisecond, "the 100ms readiness interval must reject at least two ticks while the other partition is not owned")
			after := fanouttest.LastOn(t, w.ops.Leader(stream), stream, subject)
			if after.Sequence != before.Sequence {
				t.Fatalf("readiness put at %d while another partition was %s; previous put %d", after.Sequence, phase, before.Sequence)
			}
			if phase == "acquiring" || phase == "acquiring-old-owner" || phase == "damaged" || phase == "other-holder" || phase == "other-term" {
				entry, err := live.Get(testnats.Context(t), "1")
				if err != nil || entry == nil || time.Since(entry.Created()) >= 7*time.Second {
					t.Fatalf("the %s observation lacked fresh liveness: %v", phase, err)
				}
			}
		})
	}
}

func TestReadinessAndAbsenceOptionsRequirePositiveDurations(t *testing.T) {
	opts := (&world{partitions: 1}).options("invalid-options")
	opts.Pinned = &store.PinnedClient{}
	for _, name := range []string{"ReadinessEvery", "AbsenceLimit", "WakeAfter", "RetirementResendEvery"} {
		for _, invalid := range []time.Duration{0, -time.Second} {
			t.Run(name+"/"+invalid.String(), func(t *testing.T) {
				changed := opts
				reflect.ValueOf(&changed).Elem().FieldByName(name).SetInt(int64(invalid))
				if _, err := service.Run(nil, changed); err == nil || !strings.Contains(err.Error(), "Options."+name) {
					t.Fatalf("Options.%s=%s answered %v; want a rejection naming the duration", name, invalid, err)
				}
			})
		}
	}
}
