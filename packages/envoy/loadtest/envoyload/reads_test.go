package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func capturedStepReader(t *testing.T) func(context.Context, StepServer, string) ([]byte, error) {
	t.Helper()
	fixtures := map[string][]byte{
		"/debug/pprof/heap":         capturedBytes(t, "nats/heap.pb.gz"),
		"/debug/pprof/heap?debug=1": capturedBytes(t, "nats/heap-debug1.txt"),
		"/varz":                     capturedBytes(t, "nats/varz.json"),
		"/raftz":                    capturedBytes(t, "nats/raftz.json"),
		"memory.current":            capturedBytes(t, "node/memory.current"),
		"memory.stat":               capturedBytes(t, "node/memory.stat"),
		"io.stat":                   capturedBytes(t, "node/io.stat"),
		"io.pressure":               []byte(testIOPressure),
		"diskstats":                 []byte(testDiskLine),
	}
	page0, terminal := capturedBytes(t, "nats/jsz-page-0.json"), capturedBytes(t, "nats/jsz-page-1.json")
	return func(_ context.Context, _ StepServer, path string) ([]byte, error) {
		if strings.HasPrefix(path, "/jsz?") {
			u, err := url.Parse(path)
			if err != nil {
				return nil, err
			}
			if u.Query().Get("offset") == "0" {
				return page0, nil
			}
			return terminal, nil
		}
		if raw, ok := fixtures[path]; ok {
			return raw, nil
		}
		if account, ok := strings.CutPrefix(path, "/raftz?acc="); ok {
			return accountRaftz(page0, account)
		}
		return nil, fmt.Errorf("unexpected required read %s", path)
	}
}

func accountRaftz(jsz []byte, account string) ([]byte, error) {
	page, err := ParseJszPage(jsz)
	if err != nil {
		return nil, err
	}
	groups := map[string]RaftGroup{}
	add := func(cluster *JszClusterInfo) {
		if cluster != nil && len(cluster.Replicas) > 0 {
			groups[cluster.RaftGroup] = RaftGroup{State: "FOLLOWER", Size: 3}
		}
	}
	for _, detail := range page.AccountDetails {
		if detail.Name != account {
			continue
		}
		for _, stream := range detail.Streams {
			add(stream.Cluster)
			for _, consumer := range stream.Consumers {
				add(consumer.Cluster)
			}
		}
	}
	return json.Marshal(map[string]map[string]RaftGroup{account: groups})
}

func TestAStepReadsTheRaftGroupsOfEachAccountWithJetStream(t *testing.T) {
	t.Parallel()
	collector := &StepCollector{Now: time.Now, Servers: []StepServer{{Name: "nats-0"}}, Read: capturedStepReader(t)}
	read := collector.collectServer(t.Context(), collector.Servers[0])
	if len(read.RaftzSnapshot.Groups) != 1 || read.RaftzSnapshot.Groups[0].Account != "SYS" {
		t.Fatalf("/raftz with no account lists %+v, want the system account's one group", read.RaftzSnapshot.Groups)
	}
	if len(read.RaftzAccounts) != 1 {
		t.Fatalf("the step read the Raft groups of %+v, want the one account with JetStream", read.RaftzAccounts)
	}
	envoy := read.RaftzAccounts[0]
	if envoy.Account != AccountENVOY || envoy.Groups == nil || *envoy.Groups < 5 || *envoy.Groups != envoy.Replicated || envoy.Read.Error != nil || envoy.Read.Path != "/raftz?acc=ENVOY" {
		t.Errorf("the account's read is %+v with %v groups, want one for each of the %d replicated streams and consumers", envoy, envoy.Groups, envoy.Replicated)
	}
}

func TestAStepWhoseReadsLieMoreThanFiveSecondsApartIsFailed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"within bound", "delayed start", "delayed response", "delayed terminal page", "missing read", "missing memstats", "incorrect memstats sum"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := &eventTestClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			readFixture := capturedStepReader(t)
			collector := &StepCollector{Now: clock.Now, RequireEmptyTerminalPage: true, Servers: []StepServer{{Name: "nats-0"}, {Name: "nats-1"}, {Name: "nats-2"}}, PublishAckSamples: []time.Duration{time.Millisecond, 2 * time.Millisecond}, FetchSamples: []time.Duration{3 * time.Millisecond}}
			collector.BeforeRead = func(ctx context.Context, server StepServer, path string) error {
				if name == "delayed start" && server.Name == "nats-0" && path == "/varz" {
					return clock.Sleep(ctx, 6*time.Second)
				}
				return nil
			}
			var storing sync.Mutex
			store := judgeTestStore{}
			collector.StoreRead = func(_ context.Context, server, path string, raw []byte) (ObjectRef, error) {
				storing.Lock()
				defer storing.Unlock()
				name := server + " " + path
				store[name] = bytes.Clone(raw)
				return ObjectRef{Object: name, Bytes: uint64(len(raw)), SHA256: sha256Hex(raw), ObjectGeneration: "7"}, nil
			}
			collector.Read = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
				if server.Name == "nats-0" {
					if name == "delayed response" && path == "/varz" || name == "delayed terminal page" && strings.Contains(path, "terminal=true") {
						if err := clock.Sleep(ctx, 6*time.Second); err != nil {
							return nil, err
						}
					}
					if name == "missing read" && path == "/raftz" {
						return nil, errors.New("required response was missing")
					}
				}
				raw, err := readFixture(ctx, server, path)
				if server.Name == "nats-0" && path == "/debug/pprof/heap?debug=1" {
					if name == "missing memstats" {
						raw, _, _ = bytes.Cut(raw, []byte("# runtime.MemStats"))
					}
					if name == "incorrect memstats sum" {
						raw = bytes.Replace(raw, []byte("# GCSys = "), []byte("# GCSys = 1"), 1)
					}
				}
				return raw, err
			}
			record, err := collector.Collect(context.Background(), "memory", 0, 1)
			wantPass := name == "within bound"
			if err != nil || wantPass != (len(record.Failures) == 0) || record.Collection.Within5S != wantPass {
				t.Fatalf("step %s: within_5s=%t error=%v failures=%+v", name, record.Collection.Within5S, err, record.Failures)
			}
			if len(record.Servers) != 3 || record.PublishAck.Count != 2 || record.Fetch.Count != 1 {
				t.Fatalf("missing server or latency summaries: %+v", record)
			}
			if name == "delayed response" && !strings.Contains(record.Failures[len(record.Failures)-1].Detail, "nats-0: /varz ended at 6.000s and took 6.000s") {
				t.Fatalf("the failures %+v do not name the slow server, its read and how long it took", record.Failures)
			}
			if strings.HasPrefix(name, "delayed") && (record.Collection.SpanS == nil || *record.Collection.SpanS < 6) {
				t.Fatalf("delayed interval excluded from collection: %+v", record.Collection)
			}
			for _, server := range record.Servers {
				if len(server.JSZPages) != 3 {
					t.Fatalf("%s terminal page was not read: %+v", server.Server, server.JSZPages)
				}
				for _, read := range stepReads(&server) {
					if read.StartedAt.IsZero() || read.FinishedAt.IsZero() {
						t.Fatalf("missing timestamps for %s %s", server.Server, read.Path)
					}
					if read.Error == nil && read.CompletedAt == nil {
						t.Fatalf("successful read has no completion: %+v", *read)
					}
				}
			}
			planted := name == "missing memstats" || name == "incorrect memstats sum"
			m := judgeRunOf("h-v-memory")
			m["steps"] = []any{record}
			report := judgeOK(t, sideAJudges(), "h-v-memory", m, JudgeOptions{Attempt: store})
			if want := map[bool]ClauseStatus{true: ClauseFail, false: ClausePass}[planted]; statusOf(report, "memory.memstats") != want {
				t.Fatalf("memory.memstats does not read %s from the step's stored debug=1 profiles\n%s", want, verdictText(report))
			}
			if raw := store["nats-0 /debug/pprof/heap?debug=1"]; planted == bytes.Equal(raw, capturedBytes(t, "nats/heap-debug1.txt")) {
				t.Fatalf("the step stored nats-0's debug=1 profile as the server answered it: %t, want the plant in what it stored: %t", !planted, planted)
			}
			if wantPass {
				if record.Servers[0].MemStats == nil || record.Servers[0].MemStatsSumHolds == nil || !*record.Servers[0].MemStatsSumHolds {
					t.Fatal("MemStats sum was not checked")
				}
				if rate, err := KVWriteRate(10, 30, 10*time.Second); err != nil || rate != 2 {
					t.Fatalf("KV writes/s=%v %v", rate, err)
				}
				if got := StreamBytesPerDeliveredMessage(1000, 4); got == nil || *got != 250 {
					t.Fatalf("stream bytes/delivery=%v", got)
				}
				var resources ProcessResourceSummary
				at := clock.Now()
				if err := resources.Observe(at, 100, time.Second); err != nil {
					t.Fatal(err)
				}
				if err := resources.Observe(at.Add(time.Second), 80, 1500*time.Millisecond); err != nil {
					t.Fatal(err)
				}
				if *resources.PeakMemoryBytes != 100 || *resources.EndMemoryBytes != 80 || *resources.PeakCPUCores != 0.5 || *resources.EndCPUCores != 0.5 {
					t.Fatalf("peak/end resources: %+v", resources)
				}
			}
		})
	}
	t.Run("servers collect concurrently", func(t *testing.T) {
		t.Parallel()
		fixture := capturedStepReader(t)
		var mu sync.Mutex
		started := map[string]bool{}
		ready := make(chan struct{})
		collector := &StepCollector{Servers: []StepServer{{Name: "first"}, {Name: "second"}, {Name: "third"}}}
		collector.Read = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
			if path == "/debug/pprof/heap" {
				mu.Lock()
				started[server.Name] = true
				if len(started) == 3 {
					close(ready)
				}
				mu.Unlock()
				select {
				case <-ready:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return fixture(ctx, server, path)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if record, err := collector.Collect(ctx, "memory", 0, 1); err != nil || len(record.Failures) != 0 {
			t.Fatal(err, record.Failures)
		}
	})
}

func TestTheMemoryRunHasNoAuditSubscriber(t *testing.T) {
	t.Parallel()
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("subscriber_present=%t", present), func(t *testing.T) {
			t.Parallel()
			before := capturedBytes(t, "audit/subsz-ENVOY-before.json")
			after := capturedBytes(t, "audit/subsz-ENVOY-after.json")
			fixture := capturedStepReader(t)
			var accounts []string
			collector := &StepCollector{CheckNoAuditSubscribers: true, Servers: []StepServer{{Name: "nats-0", Accounts: []string{"ENVOY", "SYS", "NOJS", "AUDIT"}}}}
			collector.Read = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
				if strings.HasPrefix(path, "/subsz?") {
					u, err := url.Parse(path)
					if err != nil {
						return nil, err
					}
					if u.Query().Get("subs") != "1" || u.Query().Get("test") != "$JS.EVENT.ADVISORY.API" {
						return nil, fmt.Errorf("wrong advisory filter: %s", path)
					}
					account := u.Query().Get("acc")
					accounts = append(accounts, account)
					if present && account == "ENVOY" {
						return after, nil
					}
					return before, nil
				}
				return fixture(ctx, server, path)
			}
			record, err := collector.Collect(context.Background(), "memory", 0, 1)
			if err != nil || present != (len(record.Failures) != 0) || record.Collection.Within5S == present {
				t.Fatalf("audit subscriber present=%t: %v %+v", present, err, record.Failures)
			}
			if !slices.Equal(accounts, []string{"ENVOY", "SYS", "NOJS", "AUDIT"}) {
				t.Fatalf("not every account checked: %v", accounts)
			}
			read := record.Servers[0].AdvisorySubscribers[0]
			if read.Subscriptions == nil || (*read.Subscriptions > 0) != present {
				t.Fatalf("subscriber evidence: %+v", read)
			}
		})
	}
}

func TestTheMemoryRunStepsFromOneToTenTimesInFivePointsOrMore(t *testing.T) {
	t.Parallel()
	const file = "runs/h-v-memory.yaml"
	var steps []float64
	for _, phase := range readCommittedRun(t, file).Phases {
		steps = append(steps, phase.Steps...)
	}
	points := slices.Compact(slices.Sorted(slices.Values(steps)))
	if len(points) < 5 || points[0] != 1 || points[len(points)-1] != 10 || !slices.Equal(steps, points) {
		t.Fatalf("%s steps through %v, want five points or more that rise from 1 to 10", file, steps)
	}
}
