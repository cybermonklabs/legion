package envoyload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The runs that envoy-judge fanout-table -make-record makes, two for each arm, each built from the
// harness's own section types with its trace: a deciding run of the arm's seed-20903 load file at
// 2 partitions, with its one-times, ten-times and full-store phases, the decision trace off in the
// measured phases and on from the full-store phase's start, and a full-store phase whose drain
// finished; and a deciding run of the arm's worst kill at ten times, as its kill file runs it.
// Each case of fanout_table_test.go is a stated edit of them.

// fanoutMadeT0 is the made records' start.
var fanoutMadeT0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// fanoutMadePartitions, fanoutMadeBatch and fanoutMadeSeed are the made runs' partition count,
// ENVOY_FANOUT_BATCH and seed.
const (
	fanoutMadePartitions = 2
	fanoutMadeBatch      = 256
	fanoutMadeSeed       = 20903
)

// The phases of each arm's worst kill, named as its kill file names them: on the scanning arm the
// kill of the larger partition share, on the read-once arm the kill of the router's replica.
const (
	fanoutKillScanPhase   = "kill-delivering-replica"
	fanoutKillRouterPhase = "kill-router-owner"
)

// fanoutMadeReplicaMemory and fanoutMadeNATSMemory are each phase's peak memory of a replica's
// steady window and each NATS server's memory.current at its step reads, in the made records.
var (
	fanoutMadeReplicaMemory = map[string]uint64{"one-times": 900 << 20, "ten-times": 2 << 30, fanoutFullStorePhase: 1 << 30,
		fanoutKillScanPhase: 2 << 30, fanoutKillRouterPhase: 2 << 30}
	fanoutMadeNATSMemory = map[string]uint64{"one-times": 3 << 30, "ten-times": 6 << 30, fanoutFullStorePhase: 4 << 30,
		fanoutKillScanPhase: 6 << 30, fanoutKillRouterPhase: 6 << 30}
)

// fanoutMadePhase is one phase of a made run: its name, scale, ramp and duration, its decision
// trace, its deliveries, the multiple of the one-times phase's stored kinds that the stores hold
// outside the full-store phase at its end, its copy lag, and the peak and mean CPU in cores of
// nats-0's steady window, each other server's a quarter core more for each place it stands after.
type fanoutMadePhase struct {
	name      string
	scale     string
	ramp      time.Duration
	duration  time.Duration
	trace     string
	delivered int
	stored    uint64
	copyLag   LatencySummary
	peakCPU   float64
	meanCPU   float64
}

var fanoutMadePhases = []fanoutMadePhase{
	{"one-times", "1", 2 * time.Minute, 15 * time.Minute, "off", 4000, 1, LatencySummary{Count: 3000, P50MS: new(40.0), P99MS: new(180.0), MaxMS: new(600.0)}, 0.75, 0.5},
	{"ten-times", "10", 2 * time.Minute, 15 * time.Minute, "off", 40000, 11, LatencySummary{Count: 30000, P50MS: new(55.0), P99MS: new(400.0), MaxMS: new(1500.0)}, 2.5, 1.75},
	{fanoutFullStorePhase, "1", 0, 11 * time.Minute, "on", 6000, 11, LatencySummary{Count: 2948, P50MS: new(900.0), P99MS: new(4000.0), MaxMS: new(9000.0)}, 9, 7.5},
}

// fanoutMadeAPIRequestsPerS is the replicas' JetStream API requests a second over a made phase's
// steady window at scale 1, two in three of them direct gets and the rest stream infos.
const fanoutMadeAPIRequestsPerS = 100

// fanoutMadeKindBytes is a made record's stored bytes of one message or key of each kind, by its
// kind or else its store, with fanoutMadeKindBytesDefault for any other.
var fanoutMadeKindBytes = map[string]uint64{
	kindCopy: 1800, kindBurstCopy: 1800, kindLateCopy: 1800, native.MarkerTerm: 900,
	"KV_" + topology.FanoutLivenessBucket: 96, "KV_" + native.PositionsBucket: 210, "KV_" + native.PresenceBucket: 420,
	kindPassCopy: 2100, kindValidation: 140,
}

const fanoutMadeKindBytesDefault = 380

// fanoutMadeOutside is how many of each kind the one-times phase's step leaves in the stores, by
// its kind or else its form; the later steps hold a multiple of it (fanoutMadePhase.stored).
var fanoutMadeOutside = map[string]uint64{
	kindCopy: 3000, native.MarkerTerm: 40, native.MarkerRegistration: 40, native.MailboxFencePrefix + "<partition>": 2,
	"owner.<partition>": 2, "checkpoint.<partition>": 2, "context.<partition>.<sid>.<ctx>": 40, kindNonceKey: 4, kindPurgeMarker: 8,
	"<partition>": 2, kindReceipt: 40, kindPresence: 20, native.CopyFencePrefix + "<partition>": 2, kindRecord: 1,
	kindPassCopy: 30, kindValidation: 1, topology.ControlFanoutPrefix + "fence.0": 1, native.AuthorityIndexSubject: 1,
}

// fanoutMadeInside is how many of each kind the full-store phase stores.
var fanoutMadeInside = map[string]uint64{
	kindBurstCopy: 2048, kindLateCopy: 900, "checkpoint.<partition>": 2, kindPurgeMarker: 8, "<partition>": 2,
	kindReceipt: 30, kindPresence: 10, native.CopyFencePrefix + "<partition>": 1, kindPassCopy: 22,
}

// fanoutMadeKinds is a made run's stored kinds at the end of the step of phase: the one-times
// step's kinds outside the full-store phase times its multiple, those of the full-store phase
// inside it where the step is that phase's, each kind's largest record half again its mean, each
// store's read of them, and from the phase's start.
func fanoutMadeKinds(phase fanoutMadePhase, layout string, read time.Time, from *time.Time) StoredKinds {
	rows := storedKindRows()
	kinds := StoredKinds{FullStoreFrom: from, Stores: []StoredKindStore{}, Kinds: []StoredKind{}}
	count := func(table map[string]uint64, row storedKindRow, kind string) uint64 {
		if row.store == "KV_"+topology.FanoutLivenessBucket && row.form == "router" ||
			strings.HasSuffix(row.form, "router") && layout != NativeLayoutRouter || row.form == "routing.router.<sid>.<ctx>" {
			return 0
		}
		if n, ok := table[kind]; ok && kind != "" {
			return n
		}
		return table[row.form]
	}
	size := func(row storedKindRow, kind string) uint64 {
		if n, ok := fanoutMadeKindBytes[kind]; ok && kind != "" {
			return n
		}
		if n, ok := fanoutMadeKindBytes[row.store]; ok {
			return n
		}
		return fanoutMadeKindBytesDefault
	}
	read_ := map[string]uint64{}
	for _, row := range rows {
		names := row.kinds
		if names == nil {
			names = []string{""}
		}
		for _, kind := range names {
			k := StoredKind{Store: row.store, Form: row.form, Kind: kind}
			k.Outside.Count = phase.stored * count(fanoutMadeOutside, row, kind)
			if phase.name == fanoutFullStorePhase {
				k.Inside.Count = count(fanoutMadeInside, row, kind)
			}
			k.Outside.Bytes, k.Inside.Bytes = k.Outside.Count*size(row, kind), k.Inside.Count*size(row, kind)
			if k.Outside.Count > 0 {
				k.Outside.Largest = size(row, kind) * 3 / 2
			}
			if k.Inside.Count > 0 {
				k.Inside.Largest = size(row, kind) * 3 / 2
			}
			read_[row.store] += k.Outside.Count + k.Inside.Count
			kinds.Kinds = append(kinds.Kinds, k)
		}
	}
	for i, stream := range storedKindStores {
		kinds.Stores = append(kinds.Stores, StoredKindStore{Stream: stream, Filter: storedKindFilter(stream, rows), LastSeq: read_[stream] + 7,
			Read: read_[stream], StartedAt: read.Add(time.Duration(i) * time.Second), EndedAt: read.Add(time.Duration(i+1) * time.Second),
			NoKindSubjects: []string{}})
	}
	return kinds
}

// fanoutMadeKillSuffix names an arm's made kill run beside its made load run, which the arm names.
const fanoutMadeKillSuffix = "-kill"

// fanoutMadeRunNames is arm's made runs: its load run and its kill run.
func fanoutMadeRunNames(arm string) []string { return []string{arm, arm + fanoutMadeKillSuffix} }

// fanoutTableMadeRun is the made record of run, an arm's load run or kill run
// (fanoutMadeRunNames), and its trace's lines.
func fanoutTableMadeRun(run string) (*EndRecord, []TracedRequest, error) {
	arm, kill := strings.CutSuffix(run, fanoutMadeKillSuffix)
	if arm != NativeLayoutScan && arm != NativeLayoutRouter {
		return nil, nil, fmt.Errorf("-make-record names arm %q: an arm is %s or %s", arm, NativeLayoutScan, NativeLayoutRouter)
	}
	runID := "fanout-table-" + run
	at := func(d time.Duration) time.Time { return fanoutMadeT0.Add(d) }
	madePhases, fileName, stopped := fanoutMadePhases, "load", 1
	killParams := map[string]any{"messages_after_move": 200}
	if kill {
		fileName, stopped = fanoutKillScanPhase, 0
		if arm == NativeLayoutRouter {
			fileName, killParams["owner"] = fanoutKillRouterPhase, killOwnerRouter
		}
		phase := fanoutMadePhases[1]
		phase.name = fileName
		madePhases = []fanoutMadePhase{phase}
	}
	file := fmt.Sprintf("runs/native/%s/%s-p%d-s%d.yaml", arm, fileName, fanoutMadePartitions, fanoutMadeSeed)
	rf := RunFile{
		Checks: []string{"fanout-v-bench-run"}, Driver: DriverNative, Executor: ExecutorLoad, Seed: fanoutMadeSeed,
		Native: &RunNative{NativeSetup: NativeSetup{Layout: arm, Partitions: fanoutMadePartitions}, StoppedReplicas: stopped, Deciding: true},
		Builds: []RunBuild{{Program: programFanout, Commit: "benchmark", Settings: map[string]string{fanoutBatchSetting: fmt.Sprint(fanoutMadeBatch)}},
			{Program: programNATSServer, Version: "2.15.4"}},
		Programs: []RunProgram{{Program: programFanout}},
		Settle:   RunSettle{Bound: "2m"},
	}
	for _, p := range madePhases {
		phase := RunPhase{Name: p.name, Scale: p.scale, Ramp: p.ramp.String(), Duration: p.duration.String(), DecisionTrace: p.trace}
		switch {
		case p.name == fanoutFullStorePhase:
			phase.Events = []PhaseEvent{{Event: fillMailboxes, At: "0s", Params: map[string]any{"hold": "1m", "drain_bound": "10m"}}}
		case kill:
			phase.Events = []PhaseEvent{{Event: "kill_delivering_replica", At: fanoutMadeKillAt.String(), Params: killParams}}
		}
		rf.Phases = append(rf.Phases, phase)
	}
	data, err := yaml.Marshal(rf)
	if err != nil {
		return nil, nil, err
	}
	meta, err := (&EffectiveRun{Run: rf, Observers: []string{ObserverCore}}).Meta(file, data)
	if err != nil {
		return nil, nil, err
	}
	meta.Variant = VariantNormal
	meta.MustPass = true
	meta = meta.normalized()

	var phases, steps []any
	var windows, natsWindows [][]ReplicaWindow
	replicas := []string{fanoutInstanceID(0), fanoutInstanceID(1)}
	windows, natsWindows = make([][]ReplicaWindow, len(replicas)), make([][]ReplicaWindow, len(jobServers))
	var fill *FullStoreRecord
	var fillRecord, killRecord EventRecord
	var from *time.Time
	var trace []TracedRequest
	var deleteSeq uint64
	start := 5 * time.Minute
	for _, p := range madePhases {
		started, rampEnd, ended := at(start), at(start+p.ramp), at(start+p.ramp+p.duration)
		settled := ended.Add(time.Minute)
		if p.name == fanoutFullStorePhase {
			from = &started
		}
		counts := StorageToReceiptSummary{Stored: p.delivered / 4, Eligible: p.delivered, Delivered: p.delivered,
			StorageToReceipt: LatencySummary{Count: p.delivered, P50MS: new(18.0), P99MS: new(140.0), MaxMS: new(400.0)}, Withheld: new(0)}
		if p.name == fanoutFullStorePhase {
			counts.Owed = new(0)
		}
		latency := func(n int, p50 float64) AnswerSummary {
			if n == 0 {
				return AnswerSummary{ByStatus: map[string]int{}}
			}
			return AnswerSummary{LatencySummary: LatencySummary{Count: n, P50MS: new(p50), P99MS: new(4 * p50), MaxMS: new(9 * p50)}, ByStatus: map[string]int{"ok": n}}
		}
		kinds := fanoutMadeKinds(p, arm, settled, from)
		streams := map[string]FanoutStreamRead{}
		for _, stream := range fanoutStreams {
			var bytes, messages uint64
			for _, k := range kinds.Kinds {
				if k.Store == stream {
					bytes, messages = bytes+k.Inside.Bytes+k.Outside.Bytes, messages+k.Inside.Count+k.Outside.Count
				}
			}
			if stream == bus.Stream {
				bytes, messages = bytes+uint64(counts.Stored)*1200, messages+uint64(counts.Stored)
			}
			streams[stream] = FanoutStreamRead{Bytes: new(bytes), Messages: new(messages), MaxBytes: new(int64(1e9)), ReadAt: settled}
		}
		events := []string{}
		switch {
		case p.name == fanoutFullStorePhase:
			events = []string{fillMailboxes}
		case kill:
			events = []string{"kill_delivering_replica"}
		}
		bytesRead := uint64(counts.Delivered) * 1900
		scale := map[string]float64{"1": 1, "10": 10}[p.scale]
		window := ended.Sub(rampEnd).Seconds()
		requests := int(fanoutMadeAPIRequestsPerS * scale * window)
		api := PhaseAPIRequests{From: rampEnd, To: ended, Requests: requests, PerS: fanoutMadeAPIRequestsPerS * scale,
			ByFamily: map[string]int{"DIRECT.GET": requests * 2 / 3, "STREAM.INFO": requests - requests*2/3}}
		phases = append(phases, map[string]any{
			"name": p.name, "profile": map[string]any{"version": "measured-synthetic", "provisional": false, "scale": p.scale, "steps": nil,
				"axes": map[string]float64{}, "seed": fanoutMadeSeed},
			"prepared_at": started.Add(-30 * time.Second), "started_at": started, "ramp_end_at": rampEnd, "ended_at": ended, "replay_rate_per_s": nil,
			"offered": OfferedMeasures{LiveSessions: 400, StoredPerSByFamily: map[string]float64{"topic": 4}, RecipientsPerMessageByKind: map[string]float64{"session": 4},
				TopicsPerSession: 3, WebhookDeliveriesPerS: map[string]map[string]float64{}},
			"counts": counts, "lost_deliveries": []LostDelivery{}, "lost_copies": LostCopies{},
			"decision_trace": DecisionTraceRecord{Intended: p.trace, Observed: p.trace},
			"settled_at":     settled, "comparison_cut_at": settled,
			"answers": R3Answers{SendDirect: latency(200, 6), SendRole: latency(0, 0), Publish: latency(counts.Stored, 4), Webhook: latency(0, 0)},
			"step":    0, "kv_writes_per_s": map[string]float64{topology.FanoutStateBucket: 4, native.PositionsBucket: 30},
			"stream_bytes_read": bytesRead, "stream_bytes_per_delivered": StreamBytesPerDeliveredMessage(bytesRead, counts.Delivered),
			"fanout_streams": streams, "stored_kinds": kinds, "copy_lag": p.copyLag, "jetstream_api_requests": api, "events": events, "fault": nil,
		})
		var servers []StepServerReads
		for i, name := range jobServers {
			read := func(path string) TimedRead {
				object := ObjectRef{Object: fmt.Sprintf("steps/%s-0/%s/%s", p.name, name, path), Bytes: 64, SHA256: strings.Repeat("a", 64), ObjectGeneration: "1"}
				return TimedRead{StartedAt: settled.Add(time.Duration(i) * time.Second), CompletedAt: new(settled.Add(time.Duration(i+1) * time.Second)), Object: &object}
			}
			servers = append(servers, StepServerReads{Server: name, HeapProfile: read("heap"), HeapDebug1: read("heap-debug1"), Varz: read("varz"),
				JSZPages: []TimedRead{read("jsz-0")}, Raftz: read("raftz"), MemoryCurrent: read("memory.current"), MemoryStat: read("memory.stat"),
				MemoryCurrentBytes: new(fanoutMadeNATSMemory[p.name]), MemoryStatValues: map[string]uint64{"anon": fanoutMadeNATSMemory[p.name] / 2}})
		}
		steps = append(steps, StepRecord{Phase: p.name, LoadFactor: scale, StartedAt: started, EndedAt: ended,
			Collection: StepCollectionWindow{EarliestStart: settled, LatestCompletion: new(settled.Add(3 * time.Second)), SpanS: new(3.0), Within5S: true},
			Servers:    servers, PublishAck: LatencySummary{Count: 0}, Fetch: LatencySummary{Count: 0}, Failures: []FailureRecord{}})
		for i := range replicas {
			windows[i] = append(windows[i], ReplicaWindow{Phase: p.name, Kind: replicaWindowSteady, From: rampEnd, To: ended, Samples: int(p.duration / (10 * time.Second)),
				PeakMemoryBytes: new(fanoutMadeReplicaMemory[p.name]), PeakCPUCores: new(0.6), MeanCPUCores: new(0.4)})
		}
		for i := range jobServers {
			natsWindows[i] = append(natsWindows[i], ReplicaWindow{Phase: p.name, Kind: replicaWindowSteady, From: rampEnd, To: ended, Samples: int(p.duration / (10 * time.Second)),
				PeakMemoryBytes: new(fanoutMadeNATSMemory[p.name]), PeakCPUCores: new(p.peakCPU + float64(i)/4), MeanCPUCores: new(p.meanCPU + float64(i)/4)})
		}
		trace = append(trace, fanoutMadePhaseTrace(p, started, kill, replicas, &deleteSeq)...)
		switch {
		case p.name == fanoutFullStorePhase:
			fill, fillRecord = fanoutMadeFill(arm, started, settled)
		case kill:
			var takeover []ProxyRequest
			killRecord, takeover = fanoutMadeKill(arm, p.name, started)
			for _, q := range takeover {
				trace = append(trace, TracedRequest{Replica: fanoutInstanceID(0), ProxyRequest: q})
			}
		}
		start += p.ramp + p.duration + 2*time.Minute
	}
	end := at(start)
	var processes []R3Process
	for i, id := range replicas {
		processes = append(processes, R3Process{Name: id, Kind: "program", InstanceID: new(id), MemorySource: "cgroup",
			ReplicaContainer: &ReplicaContainer{ReadAt: new(end), MemoryCurrent: new(fanoutMadeReplicaMemory["one-times"]), MemoryMax: new("8589934592"),
				MemoryEvents: map[string]uint64{"oom": 0}, CPUMax: &CPUMax{QuotaUsec: new(uint64(200000)), PeriodUsec: 100000}, Windows: windows[i]},
			ProcessResourceSummary: ProcessResourceSummary{PeakMemoryBytes: new(fanoutMadeReplicaMemory["ten-times"]), EndMemoryBytes: new(fanoutMadeReplicaMemory["one-times"]),
				PeakCPUCores: new(1.1), EndCPUCores: new(0.2), CPUSeconds: new(1500.0)}})
	}
	for i, name := range jobServers {
		processes = append(processes, R3Process{Name: name, Kind: "nats_server", MemorySource: "cgroup",
			Container: &NATSContainer{ReadAt: new(end), MemoryCurrent: new(fanoutMadeNATSMemory["one-times"]), MemoryMax: new("10737418240"),
				MemoryEvents: map[string]uint64{"oom": 0, "oom_kill": 0}, CPUMax: &CPUMax{QuotaUsec: new(uint64(400000)), PeriodUsec: 100000},
				CPUUsageUsec: new(uint64(5400000000)), GoMemLimit: new(""), Windows: natsWindows[i]},
			ProcessResourceSummary: ProcessResourceSummary{PeakMemoryBytes: new(fanoutMadeNATSMemory["ten-times"]), EndMemoryBytes: new(fanoutMadeNATSMemory["one-times"]),
				PeakCPUCores: new(9.5), EndCPUCores: new(0.5), CPUSeconds: new(5400.0)}})
	}
	eventRecords := map[string]any{"kill_delivering_replica": []EventRecord{killRecord}}
	if fill != nil {
		setFullStoreFields(&fillRecord, *fill)
		eventRecords = map[string]any{fillMailboxes: []EventRecord{fillRecord}}
	}
	slices.SortStableFunc(trace, func(a, b TracedRequest) int { return a.ReadAt.Compare(b.ReadAt) })
	var clusterServers []any
	for i, name := range jobServers {
		clusterServers = append(clusterServers, map[string]any{"name": name, "server_id": fmt.Sprintf("NFANOUTTABLE%d", i), "client_port": 4222 + i,
			"monitor_port": 8222 + i, "prof_port": 6060 + i})
	}
	limits := NativeStreamLimits{Mailboxes: 1e9, Notifications: 2e9, Control: 397410304}
	streams := map[string]any{topology.ControlStream: nativeControlStore(limits, "control").Stream, native.MailboxStream: topology.MailboxFixedSettings().Stream,
		bus.Stream: new(nativeNotificationsConfig(limits, "notifications"))}
	sections := &LoadSections{}
	for _, s := range []struct {
		to *json.RawMessage
		v  any
	}{
		{&sections.Cluster, map[string]any{
			"chart_archive":       map[string]any{"path": "infra/internal/natschart/nats-2.15.1.tgz", "sha256": strings.Repeat("b", 64)},
			"nats_server_version": "2.15.4", "config_sha256": strings.Repeat("c", 64),
			"servers": clusterServers, "accounts": []any{map[string]any{"name": "NOTIFICATIONS", "jetstream": true}},
			"streams": []any{},
			"native_setup": map[string]any{"layout": arm, "partitions": fanoutMadePartitions, "stream_limits": limits, "changes": []any{}, "streams": streams,
				"fanout_grant": nativeGrant{Publish: []string{}, Subscribe: []string{}}},
			"fanout_max_unsettled": map[string]float64{"0": fanoutMadeBatch, "1": fanoutMadeBatch},
			"fanout_requests":      FanoutRequestTrace{Layout: arm, Artifact: fanoutTableTraceFile(run), Requests: len(trace)},
		}},
		{&sections.Programs, []any{}}, {&sections.ProgramsNotRun, []any{}}, {&sections.Routes, []any{}}, {&sections.NotRun, []any{}},
		{&sections.Phases, phases}, {&sections.Steps, steps},
		{&sections.ConsumerReads, R3ConsumerReads{IntervalS: 10, Reads: 0, FirstAt: nil, LastAt: nil, MaxGapS: new(0.0)}},
		{&sections.Processes, processes},
		{&sections.Events, eventRecords},
		{&sections.Faults, map[string]any{}}, {&sections.Drives, map[string]any{}},
		{&sections.Replay, nil}, {&sections.Evaluator, nil}, {&sections.Audit, nil},
	} {
		if *s.to, err = json.Marshal(s.v); err != nil {
			return nil, nil, err
		}
	}
	return &EndRecord{
		Schema: ResultsSchema, RunID: runID, Status: StatusComplete, Failures: []FailureRecord{},
		Attempt: AttemptRecord{PodUID: runID, StartedAt: at(0), EndedAt: end, DeadlineAt: at(4 * time.Hour)},
		Job:     JobRecord{Namespace: "builds", Name: "envoy-harness-" + runID, UID: runID, PodName: "envoy-harness-" + runID + "-0"},
		Run:     meta,
		Harness: HarnessMeta{Commit: strings.Repeat("0", 40), Controls: []PatchRef{}, LoadgenSHA256: strings.Repeat("0", 64), GoVersion: "go1.26"},
		Builds:  []BuildResult{}, Execution: ExecutionRecord{Executor: ExecutorLoad},
		LoadOffered: true, LoadSections: sections,
		EventParts: []ObjectRef{}, ProcessOutput: []ProcessOutput{},
		Finalization: &FinalizationRecord{WorkloadCutAt: new(end), StopStartedAt: new(end), BoundS: 120, CompletedAt: new(end.Add(10 * time.Second)),
			Order: []FinalizationStep{{Step: "stop", At: end}}},
		Finalizers: []FinalizerResult{},
	}, trace, nil
}

// fanoutMadeFill is a made run's fill_mailboxes event, its phase begun at started and settled at
// settled, and its fields: a drain that finished with every checkpoint past the last source, each
// partition's windows filled to Batch inside the phase, and on the read-once arm the router's own
// count and each partition's backlog at the drain's start, five windows of the burst each.
func fanoutMadeFill(arm string, started, settled time.Time) (*FullStoreRecord, EventRecord) {
	lowered, raised := started.Add(time.Second), started.Add(61*time.Second)
	burst, backlog := fullStoreBurstWindows*fanoutMadeBatch, fullStoreBurstWindows*fanoutMadeBatch
	window := map[string]int{"0": fanoutMadeBatch, "1": fanoutMadeBatch}
	commits := map[string]int{"0": 6, "1": 5}
	m := 6
	if arm == NativeLayoutRouter {
		burst, backlog = (fullStoreBurstWindows+1)*fanoutMadeBatch, (fullStoreBurstWindows+1)*fanoutMadeBatch-fanoutMadeBatch/2
		window["router"] = fanoutMadeBatch
		commits["router"], m = 9, 9
	}
	const last = 48000
	streams := func(at time.Time, first uint64) []FullStoreStreamRead {
		return []FullStoreStreamRead{{Stream: native.MailboxStream, ReadAt: at, FirstSeq: first, LastSeq: 90000, Deleted: []uint64{}},
			{Stream: bus.Stream, ReadAt: at, FirstSeq: 1, LastSeq: last, Deleted: []uint64{}}}
	}
	drained := raised.Add(3 * time.Minute)
	drain := &FullStoreDrain{EndedAt: drained, Finished: true, Checkpoints: map[uint32]uint64{0: last, 1: last}}
	if arm == NativeLayoutRouter {
		drain.Router = new(uint64(last))
	}
	verdict := "passed"
	fill := &FullStoreRecord{Batch: fanoutMadeBatch, Before: streams(started, 1), Discard: "new", MaxBytes: 1e9, LoweredTo: 160 << 20, LoweredAt: &lowered,
		Burst: map[string]int{"0": burst, "1": burst}, BurstSources: 2*burst - 100, RaisedAt: &raised, LastSource: last,
		Backlog: map[string]int{"0": backlog, "1": backlog}, Drain: drain, DrainFinished: true, Commits: commits, M: &m, WindowMax: window,
		After: streams(settled, 1), Deletes: []uint64{}, Gone: []FullStoreGone{{Stream: native.MailboxStream, Gone: []uint64{}, Excused: []uint64{}},
			{Stream: bus.Stream, Gone: []uint64{}, Excused: []uint64{}}}, Guard: &verdict}
	phase, atS := fanoutFullStorePhase, 0.0
	record := EventRecord{Name: fillMailboxes, Phase: &phase, AtS: &atS, StartedAt: started, EndedAt: &lowered,
		Params: map[string]any{"hold": "1m", "drain_bound": "10m"}, Outcome: "made", Evidence: []EventEvidence{}, Fields: map[string]any{}}
	return fill, record
}

// fanoutMadeKillAt is when a made kill run's kill comes, after its phase's start.
const fanoutMadeKillAt = 9 * time.Minute

// fanoutMadeTraced is n requests on subject of a made trace, the k-th of them, from 1, read k
// seconds after from by replicas in turn and answered after answer(k), or never where answer is
// nil. Each mailbox-fence delete names the sequence after seq's.
func fanoutMadeTraced(subject string, n int, from time.Time, replicas []string, seq *uint64, answer func(k int) time.Duration) []TracedRequest {
	traced := make([]TracedRequest, 0, n)
	for k := 1; k <= n; k++ {
		q := ProxyRequest{Server: jobServers[0], Subject: subject, ReadAt: from.Add(time.Duration(k) * time.Second)}
		if subject == fanoutMailboxFenceDelete {
			*seq++
			q.Seq = *seq
		}
		if answer != nil {
			q.ReplyAt = new(q.ReadAt.Add(answer(k)))
		}
		traced = append(traced, TracedRequest{Replica: replicas[k%len(replicas)], ProxyRequest: q})
	}
	return traced
}

// fanoutMadePhaseTrace is a made trace's requests around made phase p, begun at started, beside a
// kill's takeover: in a phase at scale "1", 40 mailbox-fence deletes, each answered after 20
// seconds, or after 30 in the full-store phase; in a phase at scale "10", 20 deletes just before its
// start, each answered after 25 seconds, and in it 350 deletes, the k-th answered after k
// milliseconds, or after 350 more in a kill run, 60 checkpoint writes, each answered after 9
// seconds, and 4 deletes no answer came for, all before a kill run's kill.
func fanoutMadePhaseTrace(p fanoutMadePhase, started time.Time, kill bool, replicas []string, seq *uint64) []TracedRequest {
	after := func(d time.Duration) func(int) time.Duration { return func(int) time.Duration { return d } }
	switch {
	case p.name == fanoutFullStorePhase:
		return fanoutMadeTraced(fanoutMailboxFenceDelete, 40, started.Add(2*time.Minute), replicas, seq, after(30*time.Second))
	case p.scale != "10":
		return fanoutMadeTraced(fanoutMailboxFenceDelete, 40, started.Add(3*time.Minute), replicas, seq, after(20*time.Second))
	}
	base := 0
	if kill {
		base = 350
	}
	return slices.Concat(
		fanoutMadeTraced(fanoutMailboxFenceDelete, 20, started.Add(-50*time.Second), replicas, seq, after(25*time.Second)),
		fanoutMadeTraced(fanoutMailboxFenceDelete, 350, started.Add(time.Minute), replicas, seq, func(k int) time.Duration { return time.Duration(base+k) * time.Millisecond }),
		fanoutMadeTraced(fanoutStateSubject(store.CheckpointKey(0)), 60, started.Add(7*time.Minute), replicas, seq, after(9*time.Second)),
		fanoutMadeTraced(fanoutMailboxFenceDelete, 4, started.Add(8*time.Minute), replicas, seq, nil))
}

// fanoutMadeKill is a made kill run's kill_delivering_replica event, fanoutMadeKillAt into its
// phase begun at started, and the survivor's requests it keeps from just before the kill. On the
// scanning arm the kill takes partition 1's owner; on the read-once arm it takes the router's
// replica, which owns partition 1 too, so partition 0's first copy waits for the router alone. The
// survivor sends 4 copies in the 16 milliseconds before the kill, each answered after 2 seconds,
// and from the kill on 350 requests, answered after 1 to 350 milliseconds in turn, among them a
// read that finds each killed liveness key gone, a write of each killed slot's owner key and each
// killed slot's state read: partition 1's three subjects filters and two multi_last chunks, the
// router's routing filter and its multi_last chunk; and 6 copies no answer came for.
func fanoutMadeKill(arm, phase string, started time.Time) (EventRecord, []ProxyRequest) {
	target, survivor := fanoutInstanceID(1), fanoutInstanceID(0)
	killed := started.Add(fanoutMadeKillAt)
	owner, slots, affected := killOwnerPartitions, []uint32{1}, []uint32{1}
	owners := map[string]string{store.OwnerKey(0): survivor, store.OwnerKey(1): target}
	renewals := map[uint32]partitionRenewal{1: {at: killed.Add(-2 * time.Second), holder: target}}
	takeovers := []PartitionTakeover{{Partition: 1, WaitsFor: []string{store.LivenessKey(1)}, RenewedAt: new(killed.Add(-2 * time.Second)), RenewedBy: target,
		FirstCopyAt: new(killed.Add(12 * time.Second)), MS: new(14000.0)}}
	if arm == NativeLayoutRouter {
		owner, slots, affected = killOwnerRouter, []uint32{1, store.RouterSlot}, []uint32{0, 1}
		owners[store.OwnerKey(store.RouterSlot)] = target
		renewals[store.RouterSlot] = partitionRenewal{at: killed.Add(-time.Second), holder: target}
		takeovers = []PartitionTakeover{
			{Partition: 0, WaitsFor: []string{store.LivenessKey(store.RouterSlot)}, RenewedAt: new(killed.Add(-time.Second)), RenewedBy: target,
				FirstCopyAt: new(killed.Add(11 * time.Second)), MS: new(12000.0)},
			{Partition: 1, WaitsFor: []string{store.LivenessKey(1), store.LivenessKey(store.RouterSlot)}, RenewedAt: new(killed.Add(-time.Second)), RenewedBy: target,
				FirstCopyAt: new(killed.Add(13 * time.Second)), MS: new(14000.0)},
		}
	}
	var sessions []string
	copySession := ""
	for n := range 16 {
		sid := scheduleSessionID(n)
		p := native.FanoutPartition(sid, fanoutMadePartitions)
		if slices.Contains(affected, p) {
			sessions = append(sessions, sid)
		}
		if p == 0 && copySession == "" {
			copySession = sid
		}
	}
	stateInfo, stateGet := "$JS.API.STREAM.INFO.KV_"+topology.FanoutStateBucket, "$JS.API.DIRECT.GET.KV_"+topology.FanoutStateBucket
	special := map[int]ProxyRequest{
		300: {Subject: stateInfo, SubjectsFilter: fanoutStateSubject(store.ContextPrefix(1)) + ">"},
		301: {Subject: stateInfo, SubjectsFilter: fanoutStateSubject("authority.1.") + ">"},
		302: {Subject: stateInfo, SubjectsFilter: fanoutStateSubject("nonce.1.") + ">"},
		303: {Subject: stateGet, MultiLast: fanoutStateSubject(store.CheckpointKey(1))},
		304: {Subject: stateGet, MultiLast: fanoutStateSubject(store.CheckpointKey(1))},
	}
	if arm == NativeLayoutRouter {
		special[280] = ProxyRequest{Subject: stateInfo, SubjectsFilter: fanoutStateSubject(store.RoutingPrefix) + ">"}
		special[281] = ProxyRequest{Subject: stateGet, MultiLast: fanoutStateSubject(store.CheckpointKey(store.RouterSlot))}
	}
	for j, slot := range slots {
		special[270+j] = ProxyRequest{Subject: "$JS.API.DIRECT.GET." + fanoutLivenessStream + "." + livenessSubject(slot), ReplyStatus: "404"}
		special[275+j] = ProxyRequest{Subject: fanoutStateSubject(store.OwnerKey(slot))}
	}
	copySubject := native.SessionMailboxPrefix + copySession + ".ctx"
	var requests []ProxyRequest
	for i := range 350 {
		q := special[i]
		if q.Subject == "" {
			q.Subject = copySubject
			if i%3 == 2 {
				q.Subject = fanoutStateSubject(store.CheckpointKey(0))
			}
		}
		q.Server, q.ReadAt = jobServers[i%len(jobServers)], killed.Add(50*time.Millisecond+time.Duration(i)*30*time.Millisecond)
		q.ReplyAt = new(q.ReadAt.Add(time.Duration(i+1) * time.Millisecond))
		requests = append(requests, q)
	}
	for j := range 6 {
		requests = append(requests, ProxyRequest{Server: jobServers[0], Subject: copySubject, ReadAt: killed.Add(65*time.Millisecond + time.Duration(j)*1700*time.Millisecond)})
	}
	for j := range 4 {
		read := killed.Add(-time.Duration(16-4*j) * time.Millisecond)
		requests = append(requests, ProxyRequest{Server: jobServers[j%len(jobServers)], Subject: copySubject, ReadAt: read, ReplyAt: new(read.Add(2 * time.Second))})
	}
	slices.SortStableFunc(requests, func(a, b ProxyRequest) int { return a.ReadAt.Compare(b.ReadAt) })
	takeover := []takeoverRequests{{Replica: survivor, Requests: requests}}
	after, resumed := map[string]string{}, map[string]*float64{}
	for key := range owners {
		after[key] = survivor
	}
	for _, t := range takeovers {
		resumed[fmt.Sprint(t.Partition)] = new(float64(t.FirstCopyAt.Add(500*time.Millisecond).Sub(killed)) / float64(time.Millisecond))
	}
	params := map[string]any{"messages_after_move": 200}
	if owner == killOwnerRouter {
		params["owner"] = owner
	}
	at := fanoutMadeKillAt.Seconds()
	record := EventRecord{Name: "kill_delivering_replica", Phase: &phase, AtS: &at, StartedAt: killed.Add(-20 * time.Millisecond), EndedAt: new(killed.Add(20 * time.Second)),
		Params: params, Outcome: "made", Evidence: []EventEvidence{}, Fields: map[string]any{
			"owner": owner, "owners_before": owners, "target_role": owner, "held_other_role": false, "instance_id": target,
			"partitions": affected, "sessions": sessions, "killed_at": killed, "no_delivery": 0,
			"next_delivery":         LatencySummary{Count: len(sessions), P50MS: new(12500.0), P99MS: new(13500.0), MaxMS: new(13500.0)},
			"partitions_resumed_ms": resumed, "partition_takeovers": takeovers, "partition_takeover_max_ms": 14000.0,
			"takeover_requests": takeover, "killed_keys": killedKeys(slots, renewals, takeover, killed), "owners_after": after,
			// The results schema requires these of every kill_delivering_replica record.
			"machine_id": target, "moved_sessions": len(sessions), "messages_after_move": 200,
		}}
	return record, requests
}

// fanoutStateSubject is key's subject in topology.FanoutStateBucket.
func fanoutStateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// fanoutTableRecordFile and fanoutTableTraceFile are the files of a made run's record and of its
// trace, which artifacts/ beside the record holds.
func fanoutTableRecordFile(run string) string { return "fanout-table-record-" + run + ".json" }
func fanoutTableTraceFile(run string) string  { return "fanout-table-trace-" + run + ".jsonl.gz" }

// fanoutTableMadeFiles is made run's record as its committed file holds it, and its trace's lines,
// one JSON TracedRequest each, which its committed file holds gzip-compressed.
func fanoutTableMadeFiles(run string) (record, trace []byte, err error) {
	rec, lines, err := fanoutTableMadeRun(run)
	if err != nil {
		return nil, nil, err
	}
	if record, err = json.MarshalIndent(rec, "", "  "); err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, line := range lines {
		if err := enc.Encode(line); err != nil {
			return nil, nil, err
		}
	}
	return append(record, '\n'), buf.Bytes(), nil
}
