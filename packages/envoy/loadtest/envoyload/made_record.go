package envoyload

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	madeFirstPhase = 3 * time.Minute
	madePhaseGap   = 4 * time.Minute
	madeStepReads  = 3 * time.Minute
	madeSessions   = 4
	madeMessages   = 12
	madeGeneration = "1"
)

type madeRecord struct {
	committedRun
	record    EndRecord
	cluster   map[string]any
	programs  []map[string]any
	phases    []PhaseRecord
	steps     []StepRecord
	consumer  R3ConsumerReads
	processes []R3Process
	evaluator EvaluatorRecord
	audit     *AuditRecord
	stored    map[string][]byte
}

func madeAt(d time.Duration) time.Time { return auditControlT0.Add(d) }

func madeObject(name string) *ObjectRef {
	return &ObjectRef{Object: name, Bytes: uint64(len(name)), SHA256: sha256Hex([]byte(name)), ObjectGeneration: madeGeneration}
}

func madeRead(name string, at time.Time) TimedRead {
	return TimedRead{StartedAt: at, CompletedAt: new(at.Add(time.Second)), Object: madeObject(name)}
}

func madeServerID(server string) string {
	return "NMADE" + strings.ToUpper(strings.ReplaceAll(server, "-", ""))
}

func newMadeRecord(files fs.FS, file, commit, runID string) (*madeRecord, error) {
	run, err := statedRun(files, RunMeta{File: file, Effective: map[string]any{"results_folder": "made"}}, commit)
	if err != nil {
		return nil, err
	}
	m := &madeRecord{committedRun: run, stored: map[string][]byte{}}
	for i, step := range owedSteps(run.run) {
		phase, err := m.phase(i, step)
		if err != nil {
			return nil, err
		}
		m.phases = append(m.phases, phase)
		m.steps = append(m.steps, m.step(step, phase))
	}
	if len(m.phases) == 0 {
		return nil, fmt.Errorf("%s states no phase", file)
	}
	m.end(runID)
	return m, m.runs()
}

func (m *madeRecord) phase(index int, step owedStep) (PhaseRecord, error) {
	started := madeAt(madeFirstPhase)
	if index > 0 {
		started = m.phases[index-1].EndedAt.Add(madePhaseGap)
	}
	rampEnd := started.Add(step.ramp)
	ended := rampEnd.Add(step.duration)
	axes := step.profile.Axes
	pf, err := committedProfiles()
	if err != nil {
		return PhaseRecord{}, err
	}
	version, _ := profileVersionOf(pf, step.phase.Profile)
	offered := madeOffered(axes)
	load := StepLoad{LoadPoint: true, Short: []string{}, StoredByFamily: map[string]FamilyStores{}, Refused: map[string]AxisRefusals{}, RefusedActions: map[string]AxisRefusals{},
		NotServed: map[string]float64{}, Lag: map[string]LatencySummary{}, Waited: map[string]int{waitedForBound: 0, waitedForTurn: 0},
		Steady: map[string]LoadCounts{"webhook_deliveries_per_s/github/push": {Planned: 1200, Sent: 1200, Accepted: 1200}}}
	for axis, planned := range step.plannedAxes() {
		load.Steady[axis] = LoadCounts{Planned: planned, Sent: planned, Accepted: planned}
	}
	for family, rate := range axes.StoredPerSByFamily.Value {
		stored := rate * step.duration.Seconds()
		load.StoredByFamily[family] = FamilyStores{Profile: stored, Stored: math.Round(stored)}
	}
	p := PhaseRecord{
		PhaseMeasures: PhaseMeasures{
			Name: step.phase.Name, Step: new(step.index),
			Profile: PhaseProfile{Version: step.phase.Profile, Provisional: version.Provisional, Scale: new(step.scale),
				Steps: step.phase.Steps, Axes: nonNilMap(step.phase.Axes), Seed: m.run.Run.Seed},
			PreparedAt: started, StartedAt: started, RampEndAt: rampEnd, EndedAt: ended,
			SettledAt: new(ended.Add(10 * time.Second)), ComparisonCutAt: ended.Add(11 * time.Second),
			ReplayRatePerS: step.phase.ReplayRatePerS, Offered: &offered, Load: &load,
			LostDeliveries: []LostDelivery{}, UndecidedDeliveries: []LostDelivery{}, UnowedReceipts: []LostDelivery{}, RoleForwards: []ForwardedRoleMessage{},
			Answers:              &R3Answers{},
			RequestAnswers:       &ObservationParts{Parts: []string{}},
			KVWritesPerS:         map[string]float64{"envoy_sessions": 3.5, "envoy_interests": 0.5},
			StreamBytesRead:      new(uint64(1200)),
			StreamReads:          map[string]StreamReads{StreamReadSession: {Consumers: madeSessions, Deliveries: madeMessages, Bytes: 1200}, StreamReadListener: {}, StreamReadService: {}, StreamReadStandIn: {}},
			StreamReadsThroughAt: new(ended.Add(10 * time.Second)),
			Events:               []string{},
		},
		Stops: []StopTranscript{},
		ServiceConsumers: serviceConsumerPhase{From: rampEnd, Until: ended,
			Consumers: []serviceConsumerComparison{}},
	}
	for _, e := range step.phase.Events {
		p.Events = append(p.Events, e.Event)
	}
	if step.phase.Fault != nil {
		p.Fault = &step.phase.Fault.Fault
		p.Events = append(p.Events, step.phase.Fault.Fault)
	}
	for _, summary := range []*AnswerSummary{&p.Answers.SendDirect, &p.Answers.SendRole, &p.Answers.Publish, &p.Answers.Webhook} {
		summary.ByStatus = map[string]int{}
	}
	listeners := m.listeners()
	for n := range madeSessions {
		p.Registrations = append(p.Registrations, RegistrationTranscript{SessionID: madeSession(n), ListenerInstance: listeners[n%len(listeners)], ListenerAddr: "http://127.0.0.1",
			At: started, SentAt: started, Topics: []string{"notifications.team." + madeSession(n)}, Status: 200})
	}
	for n := range madeMessages {
		session, stored := n%madeSessions, rampEnd.Add(time.Duration(n+1)*time.Second)
		p.Frames = append(p.Frames, FrameTranscript{SessionID: madeSession(session), ListenerInstance: listeners[session%len(listeners)], ReplyInbox: "_INBOX.made", ReplySubject: "_INBOX.made.1",
			Subject: "notifications.team." + madeSession(session), StreamSeq: uint64(1000*index + n + 1), StreamID: "made-stream", Delivered: 1,
			StoredAt: stored, ReceivedAt: stored.Add(time.Millisecond), ReceiptAt: new(stored.Add(time.Millisecond)), AnswerWord: bus.RelayReplyDone, AnsweredAt: stored.Add(time.Millisecond)})
	}
	p.count(madeMessages)
	return p, nil
}

func madeSession(n int) string { return fmt.Sprintf("load-session-%08d", n) }

func (p *PhaseRecord) count(eligible int) {
	counts := p.recount(p.Registrations, p.Frames)
	stored := 0.0
	for _, family := range p.Load.StoredByFamily {
		stored += family.Stored
	}
	counts.Stored, counts.Eligible = int(stored), eligible
	p.ServiceConsumers.Stored = counts.Stored
	p.StreamBytesPerDelivered = StreamBytesPerDeliveredMessage(*p.StreamBytesRead, counts.Delivered)
	counts.Lost, counts.Undecided = len(p.LostDeliveries), len(p.UndecidedDeliveries)
	counts.Absent = eligible - counts.Delivered - counts.Lost - counts.Undecided
	p.Counts = &counts
}

func madeOffered(axes ProfileAxes) OfferedMeasures {
	c := profileComponents(axes)
	return OfferedMeasures{
		LiveSessions:               c["live_sessions"][""],
		SessionStartsAndEndsPerMin: OfferedTurnover{Starts: c["session_starts_and_ends_per_min"]["starts"], Ends: c["session_starts_and_ends_per_min"]["ends"]},
		StoredPerSByFamily:         c["stored_per_s_by_family"],
		RecipientsPerMessageByKind: c["recipients_per_message_by_kind"],
		RegistrationsPerS:          c["registrations_per_s"][""],
		TopicsPerSession:           c["topics_per_session"][""],
		RolesHeld:                  c["roles_held"][""],
		RoleSendsPerS:              c["role_sends_per_s"][""],
		WebhookDeliveriesPerS:      axes.WebhookDeliveriesPerS.Value,
		GitHubBusiestMinute:        axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value,
		Burst:                      c["burst"][""],
		QuestionMapPerS:            c["question_map_per_s"][""],
	}
}

func (m *madeRecord) listeners() []string {
	var listeners []string
	for _, p := range m.run.Run.Programs {
		if p.Program == programListener && len(p.Generations) > 0 {
			listeners = append(listeners, p.Generations[0].InstanceID)
		}
	}
	return listeners
}

func (m *madeRecord) step(owed owedStep, phase PhaseRecord) StepRecord {
	at := phase.EndedAt.Add(madeStepReads)
	step := StepRecord{Phase: owed.phase.Name, Index: owed.index, LoadFactor: owed.factor, StartedAt: at, EndedAt: at.Add(time.Second),
		Collection: StepCollectionWindow{EarliestStart: at, LatestCompletion: new(at.Add(time.Second)), SpanS: new(1.0), Within5S: true},
		PublishAck: latencySummary([]float64{1}), Fetch: latencySummary([]float64{1}), IncludingAuditAdvisories: m.run.Run.Audit != nil, Failures: []FailureRecord{}}
	groups := int(2000 * owed.factor)
	for _, server := range jobServers {
		read := func(name string) TimedRead {
			return madeRead(fmt.Sprintf("steps/%s/%d/%s/%s", owed.phase.Name, owed.index, server, name), at)
		}
		reads := StepServerReads{Server: server, HeapProfile: read("heap.pb.gz"), HeapDebug1: read("heap-debug1.txt"), Varz: read("varz.json"),
			JSZPages: []TimedRead{read("jsz-page-0.json")}, Raftz: read("raftz.json"),
			RaftzAccounts: []AccountRaftRead{{Account: AccountENVOY, Groups: &groups, Replicated: groups, Read: read("raftz-ENVOY.json")}},
			MemoryCurrent: read("memory.current"), MemoryStat: read("memory.stat"), MemoryCurrentBytes: new(uint64(1 << 30)), MemoryStatValues: map[string]uint64{"anon": 1 << 29},
			IOStat: read("io.stat"), IOPressure: read("io.pressure"), DiskStats: read("diskstats")}
		if m.run.Run.Audit == nil {
			for _, account := range clusterAccounts(m.run) {
				reads.AdvisorySubscribers = append(reads.AdvisorySubscribers, AdvisorySubscriberRead{Account: account, Subscriptions: new(0), Read: read("subsz-" + account + ".json")})
			}
		}
		step.Servers = append(step.Servers, reads)
	}
	return step
}

func (m *madeRecord) end(runID string) {
	last := m.phases[len(m.phases)-1].EndedAt
	stopped, finished := last.Add(5*time.Minute), last.Add(6*time.Minute)
	m.record = EndRecord{
		Schema: ResultsSchema, RunID: runID, Status: StatusComplete, Failures: []FailureRecord{},
		Attempt: AttemptRecord{PodUID: runID, StartedAt: madeAt(0), EndedAt: finished, DeadlineAt: finished.Add(time.Hour)},
		Job:     JobRecord{Namespace: "builds", Name: "envoy-harness-" + runID, UID: runID, PodName: "envoy-harness-" + runID + "-0"},
		Run:     m.meta,
		Harness: HarnessMeta{Commit: m.run.Run.Harness.Commit, Controls: madePatches("", m.run.Run.Harness.Controls), LoadgenSHA256: sha256Hex([]byte("loadgen")), GoVersion: "go1.26.0"},
		Builds:  []BuildResult{}, Execution: ExecutionRecord{Executor: m.run.Executor}, LoadOffered: true,
		EventParts:   []ObjectRef{*madeObject("events-0.jsonl")},
		Finalization: &FinalizationRecord{WorkloadCutAt: &stopped, StopStartedAt: &stopped, BoundS: DefaultFinalizationBound.Seconds(), CompletedAt: &finished, Order: []FinalizationStep{}},
	}
	for _, b := range m.run.Builds {
		build := BuildResult{Program: b.Program, Drive: b.Drive, Requested: b.request(), Tags: nonNilSlice(b.Tags), LDFlags: nonNilSlice(b.LDFlags), Flags: nonNilMap(b.Flags),
			Controls: madePatches("/work/src/harness/packages/envoy/loadtest/envoyload/", b.Controls), Settings: nonNilMap(b.Settings), BeforeCounters: b.BeforeCounters, BinarySHA256: new(sha256Hex([]byte(b.Program + b.Drive)))}
		if b.Digest != "" {
			build.Digest = new(b.Digest)
		} else {
			build.Commit = new(b.Commit)
		}
		m.record.Builds = append(m.record.Builds, build)
	}
	for _, observer := range m.run.Observers {
		m.record.Finalizers = append(m.record.Finalizers, FinalizerResult{Name: observer + ".evidence", Observer: observer, Verdict: VerdictPass, Record: map[string]any{}})
	}
}

func madePatches(folder string, paths []string) []PatchRef {
	refs := make([]PatchRef, 0, len(paths))
	for _, path := range paths {
		refs = append(refs, PatchRef{Path: folder + path, SHA256: sha256Hex([]byte(path))})
	}
	return refs
}

func (m *madeRecord) runs() error {
	started, stopped := madeAt(madeFirstPhase), *m.record.Finalization.StopStartedAt
	first, last := m.phases[0].StartedAt, m.phases[len(m.phases)-1].EndedAt
	exit := 0
	output := func(program, instance string) {
		stream := func(name string) OutputStream {
			return OutputStream{Stream: name, Parts: []OutputPart{}, EOF: true, Flushed: true, Errors: []StreamError{}}
		}
		m.record.ProcessOutput = append(m.record.ProcessOutput, ProcessOutput{Program: program, InstanceID: instance, PID: new(40 + len(m.record.ProcessOutput)), StartedAt: started,
			Streams: []OutputStream{stream("stdout"), stream("stderr")}, WaitResult: &WaitResult{At: stopped, ExitCode: &exit}})
	}
	process := func(name, kind string) {
		m.processes = append(m.processes, R3Process{Name: name, Kind: kind, MemorySource: "rss", ProcessResourceSummary: ProcessResourceSummary{
			PeakMemoryBytes: new(uint64(1 << 30)), EndMemoryBytes: new(uint64(1 << 29)), PeakCPUCores: new(0.5), EndCPUCores: new(0.1), CPUSeconds: new(12.0)}})
	}
	instances, programOf := startedGenerations(m.run)
	runs := map[string]bool{}
	for _, instance := range instances {
		program, generation := m.generation(programOf[instance], instance)
		runs[program.Program] = true
		m.programs = append(m.programs, map[string]any{
			"program": program.Program, "mode": program.Mode, "measured": true, "instance_id": instance, "machine_id": program.MachineID, "edge": program.Edge,
			"address": generation.Address, "inbox_prefix": cmp.Or(generation.InboxPrefix, "_INBOX."+instance), "nats_user": cmp.Or(generation.NATSUser, instance), "account": AccountENVOY,
			"connection_names": programClientNames(program, generation)[:1], "pid": 40 + len(m.programs), "started_at": started, "ended_at": stopped, "build": program.Program, "r7_process_id": nil,
		})
		output(program.Program, instance)
		process(instance, "program")
	}
	output(evaluatorProgram, evaluatorInstanceID)
	for _, server := range jobServers {
		process(server, "nats_server")
	}
	process("harness", "harness")
	process(evaluatorInstanceID, evaluatorProgram)
	if m.run.Dispatch {
		process(postgresProgram, postgresProgram)
		m.processes[len(m.processes)-1].TreeProcesses = 9
	}

	var servers, accounts []any
	var streams []streamReplicas
	for i, server := range jobServers {
		servers = append(servers, map[string]any{"name": server, "server_id": madeServerID(server), "client_port": 4222 + i, "monitor_port": 8222 + i, "prof_port": 6060 + i})
		for _, stream := range []string{bus.Stream, "KV_envoy_sessions", "KV_envoy_interests"} {
			streams = append(streams, streamReplicas{Name: stream, Server: server, Replicas: 3, Read: madeRead("steps/"+server+"/jsz.json", last)})
		}
	}
	for _, account := range clusterAccounts(m.run) {
		accounts = append(accounts, map[string]any{"name": account, "jetstream": account == AccountENVOY})
	}
	m.cluster = map[string]any{"nats_server_version": "v2.15.3", "chart_archive": renderedChart(), "config_sha256": sha256Hex([]byte("nats.conf")),
		"servers": servers, "accounts": accounts, "streams": streams}
	m.consumer = R3ConsumerReads{IntervalS: 10, Reads: int(last.Sub(first)/(10*time.Second)) + 1, FirstAt: &first, LastAt: &last, MaxGapS: new(10.0), Streams: map[string]R3StreamReads{}}
	for _, s := range streams {
		m.consumer.Streams[s.Name] = R3StreamReads{Reads: m.consumer.Reads, FirstAt: &first, MostConsumers: 2}
	}

	m.evaluator.PrometheusVersion, m.evaluator.RulesSource, m.evaluator.RulesRendered, m.evaluator.RulesCommitted = "3.16.0", rulesSourcePath, evaluatorRulesFile, rulesCommittedPath
	m.evaluator.Intervals = EvaluatorIntervals{ProbeScrapeS: 10, ListenerScrapeS: 60, DispatchScrapeS: 60, EvaluationS: 30, AlertReadS: 5}
	m.evaluator.Alerts, m.evaluator.Targets, m.evaluator.ReadErrors = []ActiveAlert{}, []ScrapedTarget{}, []EvaluatorReadError{}
	return m.rules(started, runs)
}

func (m *madeRecord) rules(started time.Time, runs map[string]bool) error {
	file, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		return err
	}
	rules, rendered, overrides, err := evaluatorRules(file, m.run.Run.RuleOverrides, runs)
	if err != nil {
		return err
	}
	m.evaluator.Rules, m.evaluator.RuleOverrides = rules, nonNilSlice(overrides)
	m.record.Harness.Rules = &HarnessRules{Source: rulesSourcePath, Rendered: evaluatorRulesFile, RenderedSHA256: sha256Hex(rendered)}
	serves := map[string]string{}
	for i := range rules {
		if rules[i].Status == ruleNotRun {
			rules[i].Transitions = []RuleTransition{}
			continue
		}
		rules[i].Status, rules[i].Health = ruleServed, "ok"
		rules[i].Transitions = []RuleTransition{{State: ruleInactive, At: &started, ReadAt: started}}
		for _, series := range rules[i].Series {
			serves[seriesProgram(series)] += series + " 0\n"
		}
	}
	for _, p := range m.run.Run.Programs {
		if !runs[p.Program] || len(p.Generations) == 0 {
			continue
		}
		first := p.Generations[0]
		body := []byte("go_goroutines 1\n" + serves[p.Program])
		m.stored[metricsAtStartObject(first.InstanceID)] = body
		m.evaluator.MetricsAtStart = append(m.evaluator.MetricsAtStart, MetricsAtStart{Program: p.Program, InstanceID: first.InstanceID, Address: first.Address, ReadAt: started,
			Status: http.StatusOK, SHA256: sha256Hex(body), Bytes: len(body)})
	}
	return nil
}

func (m *madeRecord) generation(program, instance string) (RunProgram, RunGeneration) {
	for _, p := range m.run.Run.Programs {
		for _, g := range p.Generations {
			if p.Program == program && g.InstanceID == instance {
				return p, g
			}
		}
	}
	return RunProgram{Program: program}, RunGeneration{InstanceID: instance}
}

func (m *madeRecord) finish() (*EndRecord, error) {
	sections := &LoadSections{}
	for _, section := range []struct {
		to    *json.RawMessage
		value any
	}{
		{&sections.Cluster, m.cluster}, {&sections.Programs, m.programs}, {&sections.ProgramsNotRun, []any{}}, {&sections.Routes, []any{}}, {&sections.NotRun, []any{}},
		{&sections.Phases, m.phases}, {&sections.Steps, m.steps}, {&sections.ConsumerReads, m.consumer}, {&sections.Processes, m.processes},
		{&sections.Events, map[string]any{}}, {&sections.Faults, map[string]any{}}, {&sections.Drives, map[string]any{}},
		{&sections.Evaluator, m.evaluator}, {&sections.Audit, m.audit},
	} {
		raw, err := json.Marshal(section.value)
		if err != nil {
			return nil, err
		}
		*section.to = raw
	}
	record := m.record
	record.LoadSections = sections
	return &record, nil
}
