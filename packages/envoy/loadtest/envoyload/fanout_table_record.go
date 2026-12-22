package envoyload

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The records that envoy-judge fanout-table -make-record makes, one for each arm: a deciding run
// of the arm's seed-20903 load file at 2 partitions, built from the harness's own section types,
// with its one-times, ten-times and full-store phases, the decision trace off in the measured
// phases and on from the full-store phase's start, and a full-store phase whose drain finished.
// Each case of fanout_table_test.go is a stated edit of one of them.

// fanoutMadeT0 is the made records' start.
var fanoutMadeT0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// fanoutMadePartitions, fanoutMadeBatch and fanoutMadeSeed are the made runs' partition count,
// ENVOY_FANOUT_BATCH and seed.
const (
	fanoutMadePartitions = 2
	fanoutMadeBatch      = 256
	fanoutMadeSeed       = 20903
)

// fanoutMadeReplicaMemory and fanoutMadeNATSMemory are each phase's peak memory of a replica's
// steady window and each NATS server's memory.current at its step reads, in the made records.
var (
	fanoutMadeReplicaMemory = map[string]uint64{"one-times": 900 << 20, "ten-times": 2 << 30, fanoutFullStorePhase: 1 << 30}
	fanoutMadeNATSMemory    = map[string]uint64{"one-times": 3 << 30, "ten-times": 6 << 30, fanoutFullStorePhase: 4 << 30}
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

// fanoutTableMadeRecord is arm's made record.
func fanoutTableMadeRecord(arm string) (*EndRecord, error) {
	if arm != NativeLayoutScan && arm != NativeLayoutRouter {
		return nil, fmt.Errorf("-make-record names arm %q: an arm is %s or %s", arm, NativeLayoutScan, NativeLayoutRouter)
	}
	runID := "fanout-table-" + arm
	at := func(d time.Duration) time.Time { return fanoutMadeT0.Add(d) }
	file := fmt.Sprintf("runs/native/%s/load-p%d-s%d.yaml", arm, fanoutMadePartitions, fanoutMadeSeed)
	rf := RunFile{
		Checks: []string{"fanout-v-bench-run"}, Driver: DriverNative, Executor: ExecutorLoad, Seed: fanoutMadeSeed,
		Native: &RunNative{NativeSetup: NativeSetup{Layout: arm, Partitions: fanoutMadePartitions}, StoppedReplicas: 1, Deciding: true},
		Builds: []RunBuild{{Program: programFanout, Commit: "benchmark", Settings: map[string]string{fanoutBatchSetting: fmt.Sprint(fanoutMadeBatch)}},
			{Program: programNATSServer, Version: "2.15.4"}},
		Programs: []RunProgram{{Program: programFanout}},
		Settle:   RunSettle{Bound: "2m"},
	}
	for _, p := range fanoutMadePhases {
		phase := RunPhase{Name: p.name, Scale: p.scale, Ramp: p.ramp.String(), Duration: p.duration.String(), DecisionTrace: p.trace}
		if p.name == fanoutFullStorePhase {
			phase.Events = []PhaseEvent{{Event: fillMailboxes, At: "0s", Params: map[string]any{"hold": "1m", "drain_bound": "10m"}}}
		}
		rf.Phases = append(rf.Phases, phase)
	}
	data, err := yaml.Marshal(rf)
	if err != nil {
		return nil, err
	}
	meta, err := (&EffectiveRun{Run: rf, Observers: []string{ObserverCore}}).Meta(file, data)
	if err != nil {
		return nil, err
	}
	meta.Variant = VariantNormal
	meta.MustPass = true
	meta = meta.normalized()

	var phases, steps []any
	var windows, natsWindows [][]ReplicaWindow
	replicas := []string{fanoutInstanceID(0), fanoutInstanceID(1)}
	windows, natsWindows = make([][]ReplicaWindow, len(replicas)), make([][]ReplicaWindow, len(jobServers))
	var fill *FullStoreRecord
	var fillRecord EventRecord
	var from *time.Time
	start := 5 * time.Minute
	for _, p := range fanoutMadePhases {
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
		if p.name == fanoutFullStorePhase {
			events = []string{fillMailboxes}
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
		if p.name == fanoutFullStorePhase {
			fill, fillRecord = fanoutMadeFill(arm, started, settled)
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
	setFullStoreFields(&fillRecord, *fill)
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
		}},
		{&sections.Programs, []any{}}, {&sections.ProgramsNotRun, []any{}}, {&sections.Routes, []any{}}, {&sections.NotRun, []any{}},
		{&sections.Phases, phases}, {&sections.Steps, steps},
		{&sections.ConsumerReads, R3ConsumerReads{IntervalS: 10, Reads: 0, FirstAt: nil, LastAt: nil, MaxGapS: new(0.0)}},
		{&sections.Processes, processes},
		{&sections.Events, map[string]any{fillMailboxes: []EventRecord{fillRecord}}},
		{&sections.Faults, map[string]any{}}, {&sections.Drives, map[string]any{}},
		{&sections.Replay, nil}, {&sections.Evaluator, nil}, {&sections.Audit, nil},
	} {
		if *s.to, err = json.Marshal(s.v); err != nil {
			return nil, err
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
	}, nil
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

// fanoutTableRecordJSON is arm's made record as its committed file holds it.
func fanoutTableRecordJSON(arm string) ([]byte, error) {
	rec, err := fanoutTableMadeRecord(arm)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
