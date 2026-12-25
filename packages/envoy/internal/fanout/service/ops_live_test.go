//go:build natslive

package service_test

import (
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
		{"envoy_fanout_boundary_wait_seconds", "gauge", []string{"partition"}},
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
