//go:build natslive

package service_test

import (
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

var patchedHub = natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}

func hubFactory(t *testing.T, rule natsversion.HubRule) bus.HubGateMaker {
	t.Helper()
	return func(kind natsversion.Service, connections ...func() *natsgo.Conn) *bus.HubGate {
		return bus.NewHubGateForTest(t, kind, rule, connections...)
	}
}

func startHubReplica(t *testing.T, w *world, opts service.Options, build natsversion.HubBuild, outsideBus bool) *replica {
	t.Helper()
	proxy := testnats.StartProxy(t, w.rig.Servers[0].URL(), testnats.ProxyRecordSubjects())
	if build.Version != "" {
		proxy.AnnounceBuild(build.Version, build.GitCommit)
	}
	var conn *natsgo.Conn
	var err error
	if outsideBus {
		conn, err = natsgo.Connect(proxy.URL(), append(w.rig.Fanout.Options(t), natsgo.Name(t.Name()), natsgo.CustomInboxPrefix(store.InboxPrefix))...)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		conn, err = store.DialStorage(t.Name(), []string{proxy.URL()}, w.rig.Fanout.Seed, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the storage socket to connect", func() (bool, bool) { return conn.IsConnected(), conn.IsConnected() })
	}
	opts.Pinned = w.rig.KeepPinned(t, proxy.URL())
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := &replica{Service: s, holder: opts.Settings.Holder, conn: conn, proxy: proxy, health: httptest.NewServer(s.Handler())}
	t.Cleanup(func() {
		proxy.Restore()
		if err := s.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain %s: %v", r.holder, err)
		}
		r.health.Close()
		conn.Close()
	})
	return r
}

func hubWorld(t *testing.T) *world {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	return w
}

func requireHubRefused(t *testing.T, r *replica, cause error) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the gate refusal to reach health", func() (listenerwire.Health, bool) {
		health := r.Health()
		return health, health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, cause.Error()) || time.Since(started) >= 5*time.Second
	})
	a := r.both(t)
	if a.Health.Status != listenerwire.HealthStarting || a.Healthz != http.StatusOK || a.Readyz != http.StatusServiceUnavailable || !strings.Contains(a.Health.Error, cause.Error()) {
		t.Fatalf("hub refusal is %+v; want starting/200/503 and %v", a, cause)
	}
	started = time.Now()
	testwait.Until(t, "the refused replica to close each owner", func() ([]uint32, bool) {
		owned := r.Owned()
		return owned, len(owned) == 0 || time.Since(started) >= 5*time.Second
	})
	if owned := r.Owned(); len(owned) != 0 {
		t.Fatalf("a refused hub still owns %v", owned)
	}
	requireHubGauge(t, r, 0)
}

func requireHubGauge(t *testing.T, r *replica, want int) {
	t.Helper()
	response := httptest.NewRecorder()
	r.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var found []string
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if strings.HasPrefix(line, "envoy_fanout_hub_check{") {
			found = append(found, line)
		}
	}
	ending := " 0"
	if want == 1 {
		ending = " 1"
	}
	if len(found) != 1 || !strings.Contains(found[0], `rule="`) || !strings.HasSuffix(found[0], ending) {
		t.Fatalf("hub gauge is %v; want exactly the compiled rule's series at %d", found, want)
	}
}

func requireHubServing(t *testing.T, w *world, r *replica) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, "the allowed hub to serve every partition", func() ([]uint32, bool) {
		owned := r.Owned()
		return owned, len(owned) == int(w.partitions) && r.Health().Status == listenerwire.HealthHealthy || time.Since(started) >= 5*time.Second
	})
	if owned, health := r.Owned(), r.Health(); len(owned) != int(w.partitions) || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("allowed hub owns %v and reports %+v; want every partition and healthy", owned, health)
	}
	r.awaitHealth(t, "the serving hub's health endpoints", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)
	requireHubGauge(t, r, 1)
}

func hubStoreState(t *testing.T, w *world) map[string]uint64 {
	t.Helper()
	streams := []string{bus.Stream, native.MailboxStream, topology.ControlStream, store.ContextRecordsStream,
		"KV_" + topology.FanoutStateBucket, "KV_" + topology.FanoutLivenessBucket, "KV_" + native.PresenceBucket, "KV_" + native.PositionsBucket}
	state := make(map[string]uint64, len(streams))
	for _, stream := range streams {
		status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
		if err != nil {
			t.Fatal(err)
		}
		state[stream] = status.LastSequence
	}
	return state
}

func TestRunRequiresAHubGateFactory(t *testing.T) {
	opts := (&world{partitions: 1}).options("missing-gate")
	opts.HubGate = nil
	opts.Pinned = &store.PinnedClient{}
	if _, err := service.Run(nil, opts); err == nil || !strings.Contains(err.Error(), "HubGate") {
		t.Fatalf("Run without HubGate answered %v", err)
	}
}

func TestAPatchDeclarationOnAnUnpatchedHubGivesNotReadyAndServesNoWrite(t *testing.T) {
	for _, row := range []struct {
		name    string
		hold    []natsversion.Service
		refused bool
	}{
		{"pair-held", []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}, true},
		{"role-only", []natsversion.Service{natsversion.ServiceRoleService}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := hubWorld(t)
			before := hubStoreState(t, w)
			opts := w.options(row.name)
			opts.HubGate = hubFactory(t, natsversion.HubRule{Hold: row.hold, Patched: []natsversion.HubBuild{patchedHub}})
			r := startHubReplica(t, w, opts, natsversion.HubBuild{Version: "2.15.4", GitCommit: "unlisted"}, false)
			if !row.refused {
				requireHubServing(t, w, r)
				return
			}
			requireHubRefused(t, r, natsversion.ErrHubNotFixed)
			testwait.Span(t, 600*time.Millisecond, "a refused start must not mutate a store")
			if after := hubStoreState(t, w); !maps.Equal(before, after) {
				t.Fatalf("refused hub changed streams from %v to %v", before, after)
			}
			direct, err := natsgo.Connect(w.rig.Servers[0].URL(), append(w.rig.Fanout.Options(t), natsgo.Name(t.Name()+"-subscriptions"))...)
			if err != nil {
				t.Fatal(err)
			}
			defer direct.Close()
			for _, subject := range []string{scan.RetireSubject(0), listenerwire.MoveBackSubject} {
				if subscriptions := testnats.Subscriptions(t, direct, subject); len(subscriptions) > 0 {
					t.Fatalf("refused replica holds request subscriptions %v", subscriptions)
				}
			}
		})
	}
}

func TestAHubTheCheckRefusesStopsFanoutAndAReconnectChecksAgain(t *testing.T) {
	for _, row := range []struct {
		name                           string
		rule                           natsversion.HubRule
		build                          natsversion.HubBuild
		outside, noConnection, refused bool
	}{
		{name: "unsupported", rule: natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}}, refused: true},
		{name: "unread", rule: natsversion.HubRule{Minimum: "2.15.0"}, outside: true, refused: true},
		{name: "no-connection", rule: natsversion.HubRule{Minimum: "2.15.0"}, noConnection: true, refused: true},
		{name: "none"},
		{name: "minimum", rule: natsversion.HubRule{Minimum: "2.15.4"}, build: natsversion.HubBuild{Version: "2.15.4"}},
		{name: "later-version", rule: natsversion.HubRule{Minimum: "2.15.4"}, build: natsversion.HubBuild{Version: "2.16.0"}},
		{name: "listed-build", rule: natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}}, build: patchedHub},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := hubWorld(t)
			var logs logtest.Recorder
			opts := w.options(row.name)
			opts.Logger = slog.New(&logs)
			opts.HubGate = hubFactory(t, row.rule)
			if row.noConnection {
				opts.HubGate = func(kind natsversion.Service, _ ...func() *natsgo.Conn) *bus.HubGate {
					return bus.NewHubGateForTest(t, kind, row.rule)
				}
			}
			r := startHubReplica(t, w, opts, row.build, row.outside)
			if row.refused {
				cause := natsversion.ErrHubNotFixed
				if row.outside || row.noConnection {
					cause = natsversion.ErrHubUnread
				}
				requireHubRefused(t, r, cause)
				return
			}
			requireHubServing(t, w, r)
			if !slices.ContainsFunc(logs.Records(), func(record slog.Record) bool { return record.Message == "fan-out's hub check" }) {
				t.Fatal("the hub check logged no answer")
			}
		})
	}
	t.Run("reconnect", func(t *testing.T) {
		w := hubWorld(t)
		opts := w.options("reconnect")
		opts.HubGate = hubFactory(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}})
		r := startHubReplica(t, w, opts, patchedHub, false)
		requireHubServing(t, w, r)
		r.proxy.AnnounceBuild("2.15.4", "unlisted")
		r.proxy.Cut()
		r.proxy.Restore()
		requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	})
}

func TestAListWithNoHoldAndNoGeneralLeavesFanoutServing(t *testing.T) {
	w := hubWorld(t)
	opts := w.options("list-alone")
	opts.HubGate = hubFactory(t, natsversion.HubRule{Patched: []natsversion.HubBuild{patchedHub}})
	r := startHubReplica(t, w, opts, natsversion.HubBuild{Version: "2.15.4", GitCommit: "unlisted"}, false)
	requireHubServing(t, w, r)
}

func TestARefusedHubWritesNoOwnerKeyAndHoldsNoPartition(t *testing.T) {
	w := hubWorld(t)
	opts := w.options("no-owner")
	opts.HubGate = hubFactory(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}})
	r := startHubReplica(t, w, opts, natsversion.HubBuild{Version: "2.15.4", GitCommit: "unlisted"}, false)
	requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	before := hubStoreState(t, w)
	testwait.Span(t, time.Second, "a refused replica must start no acquisition or consumer")
	if after := hubStoreState(t, w); !maps.Equal(before, after) {
		t.Fatalf("refused acquisition changed %v to %v", before, after)
	}
	if _, err := w.ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(0))); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("refused start wrote an owner: %v", err)
	}
	r.proxy.Cut()
	r.proxy.Restore()
	requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	testwait.Span(t, 600*time.Millisecond, "a refused reconnect must not write an owner key or take a partition")
	if after := hubStoreState(t, w); !maps.Equal(before, after) {
		t.Fatalf("refused reconnect changed %v to %v", before, after)
	}
	if _, err := w.ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(0))); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("refused reconnect wrote an owner: %v", err)
	}
}

func TestARefusingFanoutWritesNothingToAnyStore(t *testing.T) {
	w := hubWorld(t)
	opts := w.options("periodic")
	opts.HubGate = hubFactory(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}})
	opts.CheckpointEvery, opts.ReadinessEvery = 100*time.Millisecond, 150*time.Millisecond
	opts.LivenessEvery, opts.FenceRefreshEvery = 200*time.Millisecond, 250*time.Millisecond
	opts.AuthorityPassEvery, opts.AuthorityRewriteEvery = 300*time.Millisecond, 350*time.Millisecond
	opts.WakeAfter, opts.RetirementResendEvery = 400*time.Millisecond, 450*time.Millisecond
	r := startHubReplica(t, w, opts, natsversion.HubBuild{Version: "2.15.4", GitCommit: "unlisted"}, false)
	requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	before := hubStoreState(t, w)
	testwait.Span(t, time.Second, "two shortened intervals of every periodic pass while refused from start")
	if after := hubStoreState(t, w); !maps.Equal(before, after) {
		t.Fatalf("refused start changed %v to %v", before, after)
	}
	r.proxy.AnnounceBuild(patchedHub.Version, patchedHub.GitCommit)
	r.proxy.Cut()
	r.proxy.Restore()
	requireHubServing(t, w, r)
	fanouttest.AwaitRenewal(t, w.ops, 0)
	r.proxy.AnnounceBuild("2.15.4", "unlisted")
	r.proxy.Cut()
	r.proxy.Restore()
	requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	testwait.Span(t, 300*time.Millisecond, "allow publishes submitted before the reconnect to finish")
	r.proxy.TakeSubjects(t)
	before = hubStoreState(t, w)
	testwait.Span(t, time.Second, "two shortened intervals of every periodic pass after refusal")
	if after := hubStoreState(t, w); !maps.Equal(before, after) {
		t.Fatalf("refused periodic passes changed %v to %v", before, after)
	}
	for _, request := range r.proxy.TakeSubjects(t) {
		if strings.HasPrefix(request, "$KV.") || strings.HasPrefix(request, native.CopyFencePrefix) || request == bus.LegionWakeTopic {
			t.Fatalf("refused replica submitted write %s", request)
		}
	}
}

func TestEachHubRuleHasItsLabel(t *testing.T) {
	for _, row := range []struct {
		name string
		rule natsversion.HubRule
		want string
	}{
		{"none", natsversion.HubRule{}, "none"},
		{"minimum", natsversion.HubRule{Minimum: "2.15.4"}, "minimum"},
		{"general", natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}}, "listed_build"},
		{"list-alone", natsversion.HubRule{Patched: []natsversion.HubBuild{patchedHub}}, "none"},
		{"pair-held", natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}, Patched: []natsversion.HubBuild{patchedHub}}, "hold"},
		{"role-held", natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceRoleService}, Patched: []natsversion.HubBuild{patchedHub}}, "none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := service.HubRuleLabel(row.rule); got != row.want {
				t.Fatalf("hub rule %+v has label %q; want %q", row.rule, got, row.want)
			}
		})
	}
}

func TestAHoldNamingOnlyOneOfCatchupAndFanoutIsInvalid(t *testing.T) {
	for _, held := range []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut} {
		rule := natsversion.HubRule{Hold: []natsversion.Service{held}, Patched: []natsversion.HubBuild{patchedHub}}
		if err := rule.Invalid(); err == nil {
			t.Fatalf("one-service hold %+v is accepted", rule)
		}
	}
}

func TestTheCompiledHubRuleIsValid(t *testing.T) {
	if rule := natsversion.CurrentHubRule(); rule.Invalid() != nil {
		t.Fatalf("compiled hub rule %+v is invalid: %v", rule, rule.Invalid())
	}
}

func TestTheCompiledHoldSeamPassesWithNoRule(t *testing.T) {
	w := hubWorld(t)
	r := startHubReplica(t, w, w.options("compiled-hold-seam"), natsversion.HubBuild{}, false)
	requireHubServing(t, w, r)
}
