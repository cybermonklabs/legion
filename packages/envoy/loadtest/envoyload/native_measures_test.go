package envoyload

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"reflect"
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
		_, lags := readStoredKinds(ctx, func(string) *nats.Conn { return conn }, nil, nil, sources)
		lag := lags.summary()
		if lag.Count != 2 || lag.P50MS == nil || lag.MaxMS == nil || *lag.P50MS < 1000 || *lag.P50MS > 1000+elapsed || *lag.MaxMS < 2000 || *lag.MaxMS > 2000+elapsed {
			t.Errorf("the copy lag is %s, want 2 copies, one of 1 to %.0f ms and one of 2 to %.0f ms", workloadRaw(lag), 1000+elapsed, 2000+elapsed)
		}
		if len(lags) != 1 || len(lags["ses_lag"]) != 2 {
			t.Errorf("the copy lags by session are %v, want both copies under ses_lag, whose mailbox holds them", lags)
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

// hotTestLedger gives each source, by its sequence, its eligible session contexts, <sid>/<ctx>.
type hotTestLedger map[uint64][]string

func (l hotTestLedger) EligibleRecipients(m StoredMessage) EligibleResult {
	result := EligibleResult{ByKind: map[string]int{}}
	for _, id := range l[m.StreamSeq] {
		result.add(RecipientSession, id)
	}
	return result
}

// A window's hot recipient is the session its publication log offered the most copies, with its
// offered copies a second and the copy lag and receipt latency of its own copies and deliveries.
// In a 2-second window ses_hot is offered 4 copies, of sources 1 to 4, and receives only the first
// two, 900 and 2500 ms after storage; ses_busy is offered 3, of sources 1 to 3, and receives each
// in 10 ms, more receipts than ses_hot; and 100 quiet sessions are offered one copy each, of source
// 5, received in 10 ms. The reading picks ses_hot, offered 2 copies a second, with its copies' lag
// of 5, 7, 1200 and 1500 ms and its receipts' p99 of 2500 ms, where every recipient's is 900 ms.
func TestAWindowsHotRecipientIsTheSessionOfferedTheMostCopies(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var messages []StoredMessage
	for seq := uint64(1); seq <= 5; seq++ {
		messages = append(messages, StoredMessage{StreamSeq: seq, Subject: "notifications.team.hot", StoredAt: start.Add(time.Duration(seq) * 100 * time.Millisecond)})
	}
	frame := func(sid string, seq uint64, after time.Duration) FrameTranscript {
		return FrameTranscript{SessionID: sid, Context: "c", StreamSeq: seq, ReceivedAt: messages[seq-1].StoredAt.Add(after)}
	}
	ledger := hotTestLedger{1: {"ses_hot/c", "ses_busy/c"}, 2: {"ses_hot/c", "ses_busy/c"}, 3: {"ses_hot/c", "ses_busy/c"}, 4: {"ses_hot/c"}}
	frames := []FrameTranscript{frame("ses_hot", 1, 900*time.Millisecond), frame("ses_hot", 2, 2500*time.Millisecond)}
	for seq := uint64(1); seq <= 3; seq++ {
		frames = append(frames, frame("ses_busy", seq, 10*time.Millisecond))
	}
	for i := range 100 {
		sid := fmt.Sprintf("ses_quiet_%03d", i)
		ledger[5] = append(ledger[5], sid+"/c")
		frames = append(frames, frame(sid, 5, 10*time.Millisecond))
	}
	lags := copyLags{"ses_hot": {1500, 5, 1200, 7}, "ses_busy": {3, 4, 5}}
	got := readHotRecipient(messages, ledger, 2, lags, frames, nil)
	want := &HotRecipient{SessionID: "ses_hot", OfferedCopiesPerS: 2,
		CopyLag:        LatencySummary{Count: 4, P50MS: new(7.0), P99MS: new(1500.0), MaxMS: new(1500.0)},
		ReceiptLatency: LatencySummary{Count: 2, P50MS: new(900.0), P99MS: new(2500.0), MaxMS: new(2500.0)}}
	if !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
		t.Errorf("the hot recipient is %s, want %s", workloadRaw(got), workloadRaw(want))
	}
	validatesAs(t, "#/$defs/hot_recipient", got)
}

// Sessions offered as many copies tie, and the lower session id is the hot recipient whatever
// order the ledger names them in; a window that offered no session a copy has none.
func TestAHotRecipientTieGoesToTheLowerSessionID(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	messages := []StoredMessage{{StreamSeq: 1, StoredAt: start}, {StreamSeq: 2, StoredAt: start}}
	ledger := hotTestLedger{1: {"ses_c/c", "ses_b/c", "ses_a/c"}, 2: {"ses_b/c", "ses_a/c"}}
	// The readings go over a map of sessions, whose order differs from one to the next.
	for range 20 {
		if got := readHotRecipient(messages, ledger, 1, copyLags{}, nil, nil); got == nil || got.SessionID != "ses_a" || got.OfferedCopiesPerS != 2 {
			t.Fatalf("the hot recipient of ses_a and ses_b, each offered 2 copies, is %s, want ses_a offered 2 a second", workloadRaw(got))
		}
	}
	if got := readHotRecipient(messages, hotTestLedger{}, 1, copyLags{}, nil, nil); got != nil {
		t.Errorf("a window that offered no session a copy has the hot recipient %s, want none", workloadRaw(got))
	}
}

// A native step records each family's copied body bytes a second: for each source stored in its
// steady window, its data bytes times its eligible sessions, distinct sessions of the contexts the
// ledger gives it, over the window's seconds, and its histogram of recipients in sessions. Each
// session holds 2 contexts. In a 10-second window team's 1,000-byte source reaches both contexts of
// ses_a and of ses_b, 2 sessions, and its 500-byte source both of ses_c, so its histogram's mean is
// 1.5 sessions, never the 3 contexts, and
// team copies 2,500 bytes, 250 a second; agent's 300-byte source reaches two contexts of ses_a,
// one session, 30 a second; and other's source reaches no one, 0 a second.
func TestANativeStepRecordsEachFamilysCopiedBodyBytes(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	messages := []StoredMessage{
		{StreamSeq: 1, Subject: "notifications.team.load.a", Bytes: 1000, StoredAt: start},
		{StreamSeq: 2, Subject: "notifications.team.load.b", Bytes: 500, StoredAt: start.Add(time.Second)},
		{StreamSeq: 3, Subject: "notifications.agent.LOADR2.ses_a", Bytes: 300, StoredAt: start.Add(2 * time.Second)},
		{StreamSeq: 4, Subject: "notifications.load.other.c", Bytes: 200, StoredAt: start.Add(3 * time.Second)},
	}
	ledger := hotTestLedger{1: {"ses_a/c0", "ses_a/c1", "ses_b/c0", "ses_b/c1"}, 2: {"ses_c/c0", "ses_c/c1"}, 3: {"ses_a/c0", "ses_a/c1"}}
	var window windowEligible
	for _, m := range messages {
		window.add(m, ledger.EligibleRecipients(m))
	}
	w := &loadWorkload{native: &nativeWorkload{}}
	record := w.nativeOffered(OfferedMeasures{StoredPerSByFamily: map[string]float64{}}, window, start, start.Add(10*time.Second))
	got := record[axisCopiedBodyBytes]
	if want := map[string]any{"team": 250.0, "agent": 30.0, "other": 0.0}; !reflect.DeepEqual(got, want) {
		t.Errorf("the step's copied body bytes are %v, want %v", got, want)
	}
	if histograms, _ := record[axisRecipientsByFamily].(map[string]any); histograms["team"].(map[string]any)["mean"] != 1.5 {
		t.Errorf("the step's recipient histograms are %v, want team's mean of 1.5 sessions", record[axisRecipientsByFamily])
	}
	validatesAs(t, "#/$defs/offered/properties/copied_body_bytes_per_s_by_family", got)
}
