package envoyload

import (
	"bytes"
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// validatesAs checks that v is what the results schema takes at fragment.
func validatesAs(t *testing.T, fragment string, v any) {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(v)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, fragment).Validate(doc); err != nil {
		t.Errorf("%s violates the schema's %s: %v", workloadRaw(v), fragment, err)
	}
}

// Each native step records its copy lag, each NATS container's CPU and the replicas' JetStream API
// requests. The copy lag is each copy's stored time less its source's, over the copies of the
// sources stored in the step's steady window, from the step's read of ENVOY_MAILBOXES; a marker,
// also one that names a source, is no copy. Each NATS container's samples give each step its
// steady window, and a fault's from the kill to the step's end, with its peak and mean CPU in
// cores, as each replica container's do, and the container's later reads keep them. The API
// requests are every $JS.API request the replicas' proxies read in the steady window, by family,
// with their rate a second over it; a request read before the window or after its cut, and a
// publish that is no API request, stay out.
func TestEachNativeStepRecordsItsCopyLagNATSCPUAndAPIRequests(t *testing.T) {
	t.Parallel()
	t.Run("copy lag", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true,
			JetStream: true, JetStreamMaxStore: 1 << 30, JetStreamMaxMemory: 64 << 20, StoreDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(srv.Shutdown)
		if !srv.ReadyForConnections(10 * time.Second) {
			t.Fatal("the server did not start")
		}
		conn := testnats.Connect(t, srv.ClientURL())
		js, err := conn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		config := *topology.MailboxFixedSettings().Stream
		config.Replicas = 1
		if _, err := js.AddStream(&config); err != nil {
			t.Fatal(err)
		}
		const mailbox = native.SessionMailboxPrefix + "ses_lag.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		before := time.Now().UTC()
		// Sources 10 and 11 were stored in the window 2 and 1 seconds before their copies; source 12
		// was not. Source 13, a registration record stored in the window, has no copy: the
		// registration marker that names it is none.
		sources := map[uint64]time.Time{10: before.Add(-2 * time.Second), 11: before.Add(-time.Second), 13: before.Add(-3 * time.Second)}
		for _, header := range []map[string]string{
			{native.HeaderSourceSeq: "10"}, {native.HeaderSourceSeq: "11"}, {native.HeaderSourceSeq: "12"},
			{native.HeaderMarker: native.MarkerRegistration, native.HeaderSourceSeq: "13"},
		} {
			msg := nats.NewMsg(mailbox)
			for key, value := range header {
				msg.Header.Set(key, value)
			}
			if _, err := js.PublishMsg(msg); err != nil {
				t.Fatal(err)
			}
		}
		elapsed := float64(time.Since(before)) / float64(time.Millisecond)
		_, lag := readStoredKinds(ctx, func(string) *nats.Conn { return conn }, nil, nil, sources)
		if lag.Count != 2 || lag.P50MS == nil || lag.MaxMS == nil || *lag.P50MS < 1000 || *lag.P50MS > 1000+elapsed || *lag.MaxMS < 2000 || *lag.MaxMS > 2000+elapsed {
			t.Errorf("the copy lag is %s, want 2 copies, one of 1 to %.0f ms and one of 2 to %.0f ms", workloadRaw(lag), 1000+elapsed, 2000+elapsed)
		}
		validatesAs(t, "#/$defs/phase/properties/copy_lag", lag)
	})
	t.Run("NATS CPU", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		var serving sync.WaitGroup
		defer serving.Wait()
		defer cancel()
		start := time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
		// Each read comes 10 seconds after the last; the container uses 2, 2.4, 1.6, 1, 3 and 2 cores
		// between its reads. Step 0's steady window is 10 to 30 seconds, with a kill at 20; step 1's
		// is 40 to 60, read after step 0's windows are recorded.
		usage := []uint64{0, 20_000_000, 44_000_000, 60_000_000, 70_000_000, 100_000_000, 120_000_000}
		n := 0
		w := natsContainerWorkload(t, ctx, &serving, func(command string) nodeAnswer {
			a := natsContainerAnswer(command, start.Add(time.Duration(n)*10*time.Second), 0)
			a.Cgroup.CPUUsageUsec = new(usage[n])
			n++
			return a
		})
		w.native = &nativeWorkload{}
		for i := range usage {
			if i == 2 {
				w.native.markFault("kill_delivering_replica", start.Add(20*time.Second))
			}
			if err := w.sampleProcesses(ctx); err != nil {
				t.Fatal(err)
			}
			if i == 3 {
				w.recordContainerWindows("ten-times", 0, start.Add(10*time.Second), start.Add(30*time.Second))
			}
		}
		w.recordContainerWindows("ten-times", 1, start.Add(40*time.Second), start.Add(60*time.Second))
		container := w.resources["nats-0"].Container
		fault := "kill_delivering_replica"
		want := []ReplicaWindow{
			{Phase: "ten-times", Kind: replicaWindowSteady, From: start.Add(10 * time.Second), To: start.Add(30 * time.Second), Samples: 3,
				PeakMemoryBytes: new(uint64(9 << 30)), PeakCPUCores: new(2.4), MeanCPUCores: new(2.0)},
			{Phase: "ten-times", Kind: replicaWindowAfterFault, Fault: &fault, From: start.Add(20 * time.Second), To: start.Add(30 * time.Second), Samples: 2,
				PeakMemoryBytes: new(uint64(9 << 30)), PeakCPUCores: new(1.6), MeanCPUCores: new(1.6)},
			{Phase: "ten-times", Step: 1, Kind: replicaWindowSteady, From: start.Add(40 * time.Second), To: start.Add(60 * time.Second), Samples: 3,
				PeakMemoryBytes: new(uint64(9 << 30)), PeakCPUCores: new(3.0), MeanCPUCores: new(2.5)},
		}
		if container == nil || !bytes.Equal(workloadRaw(container.Windows), workloadRaw(want)) {
			t.Errorf("nats-0's container is %s, want the windows %s", workloadRaw(container), workloadRaw(want))
		}
		validatesAs(t, "#/$defs/process_resources", w.resources["nats-0"])
	})
	t.Run("API requests", func(t *testing.T) {
		t.Parallel()
		trace, err := newRequestTrace(filepath.Join(t.TempDir(), fanoutTraceFile))
		if err != nil {
			t.Fatal(err)
		}
		from := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
		to := from.Add(10 * time.Second)
		at := func(d time.Duration) time.Time { return from.Add(d) }
		tally := trace.tally(from)
		for _, r := range []ProxyRequest{
			{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0", ReadAt: at(-time.Second)},
			{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0", ReadAt: at(time.Second)},
			{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout", ReadAt: at(2 * time.Second)},
			{Subject: "$JS.API.STREAM.MSG.DELETE." + native.MailboxStream, Seq: 7, ReadAt: at(3 * time.Second)},
			{Subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", ReadAt: at(4 * time.Second)},
			{Subject: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.fanout", ReadAt: at(5 * time.Second)},
			{Subject: "$JS.API.INFO", ReadAt: at(6 * time.Second)},
			{Subject: native.SessionMailboxPrefix + "ses_api.ctx", ReadAt: at(7 * time.Second)},
		} {
			if err := trace.add("fanoutproto-0", []ProxyRequest{r}); err != nil {
				t.Fatal(err)
			}
		}
		trace.cutTally(tally, to)
		if err := trace.add("fanoutproto-1", []ProxyRequest{
			{Subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", ReadAt: at(8 * time.Second)},
			{Subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", ReadAt: at(11 * time.Second)},
		}); err != nil {
			t.Fatal(err)
		}
		got := trace.closeTally(tally)
		want := PhaseAPIRequests{From: from, To: to, Requests: 7, PerS: 0.7,
			ByFamily: map[string]int{"DIRECT.GET": 2, "STREAM.MSG.DELETE": 1, "STREAM.INFO": 2, "CONSUMER.MSG.NEXT": 1, "INFO": 1}}
		if !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("the step's API requests are %s, want %s", workloadRaw(got), workloadRaw(want))
		}
		validatesAs(t, "#/$defs/phase/properties/jetstream_api_requests", got)
	})
}
