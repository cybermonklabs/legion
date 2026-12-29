package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

const (
	madeFirstPhase    = 3 * time.Minute
	madePhaseGap      = 4 * time.Minute
	madeStepReads     = 3 * time.Minute
	madeRunStop       = 5 * time.Minute
	madeSessions      = 4
	madeMessages      = 12
	madeEventSessions = 2 * madeSessions
	madeGeneration    = "1"
	madeStoreClass    = "build-scratch"
	madeMessageBytes  = 100
	madeAbsent        = "load-session-absent"
	madeRole          = "load-role-made"
	madeVersion       = "made"
	madeSettle        = 10 * time.Second
	madeStreamID      = "made-stream"
	madeStreamAge     = 72 * time.Hour
	madeFirstSeq      = 1
	madeUnfollowed    = "notifications.github.made"
	// madeUnfollowedSeq is past each sequence of the messages that a made event adds later. Each
	// phase of a run leaves madeUnfollowedGap sequences after its own for the fault that it plants.
	madeUnfollowedSeq = 1_000_000
	madeUnfollowedGap = 10

	madePrometheusVersion = "3.16.0"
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
	away      []SessionAbsence
	claims    []RoleClaim
	endStop   map[string]any
	routes    []map[string]any
	stored    map[string][]byte
}

func madeAt(d time.Duration) time.Time { return auditControlT0.Add(d) }

func madeObject(name string) *ObjectRef {
	return &ObjectRef{Object: name, Bytes: uint64(len(name)), SHA256: sha256Hex([]byte(name)), ObjectGeneration: madeGeneration}
}

func (m *madeRecord) put(name string, data []byte) *ObjectRef {
	m.stored[name] = data
	return &ObjectRef{Object: name, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: madeGeneration}
}

func madeRead(name string, at time.Time) TimedRead {
	return TimedRead{StartedAt: at, CompletedAt: new(at.Add(time.Second)), Object: madeObject(name)}
}

func madeServerID(server string) string {
	return "NMADE" + strings.ToUpper(strings.ReplaceAll(server, "-", ""))
}

func madeEffective(commit string) map[string]any {
	builds := []any{map[string]any{"program": programListener, "commit": commit}, map[string]any{"program": programDispatch, "commit": commit}}
	return map[string]any{"results_folder": "made", "builds": builds}
}

func newMadeRecord(files fs.FS, file, commit, runID string) (*madeRecord, error) {
	run, err := statedRun(files, RunMeta{File: file, Effective: madeEffective(commit)}, commit)
	if err != nil {
		return nil, err
	}
	m := &madeRecord{committedRun: run, stored: map[string][]byte{}}
	m.record.EventParts = []ObjectRef{}
	for i, step := range owedSteps(run.run) {
		phase, err := m.phase(i, step)
		if err != nil {
			return nil, err
		}
		reads, err := m.step(step, phase)
		if err != nil {
			return nil, err
		}
		m.phases, m.steps = append(m.phases, phase), append(m.steps, reads)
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
	for axis, planned := range step.plannedAxes(math.Inf(1)) {
		load.Steady[axis] = LoadCounts{Planned: planned, Sent: planned, Accepted: planned}
	}
	load.Lag[actionProfileSettle] = LatencySummary{Count: 1, P50MS: new(0.5), P99MS: new(0.5), MaxMS: new(0.5)}
	if asked := load.Steady[questionMapAxis].Sent; asked > 0 {
		load.Lag[actionQuestionMap] = LatencySummary{Count: int(math.Ceil(asked)), P50MS: new(0.5), P99MS: new(1.0), MaxMS: new(2.0)}
	}
	for family, rate := range axes.StoredPerSByFamily.Value {
		stored := rate * step.duration.Seconds()
		load.StoredByFamily[family] = FamilyStores{Profile: stored, Stored: math.Round(stored)}
	}
	excusing := slices.ContainsFunc(m.run.Builds, func(b BuildSpec) bool { return b.Drive == "" && b.BeforeCounters })
	for family, planned := range step.scheduledFamilies(m.run.Run.Seed, excusing) {
		planned.Stored = load.StoredByFamily[family].Stored
		load.StoredByFamily[family] = planned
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
			KVWritesPerS:         map[string]float64{"envoy_sessions": 3.5, "envoy_interests": 0.5},
			StreamReads:          map[string]StreamReads{StreamReadListener: {}, StreamReadService: {}, StreamReadStandIn: {}},
			StreamReadsThroughAt: new(ended.Add(10 * time.Second)),
			Events:               []string{},
		},
		Stops:       []StopTranscript{},
		TCPCounters: &PhaseTCPCounters{Start: madeTCPCounters(started, 500), End: madeTCPCounters(ended, 900)},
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
	if index > 0 {
		before := m.phases[index-1].Sessions
		p.Sessions.Carried = before.Carried + before.Started
	}
	listeners := m.listeners()
	for n := range madeSessions {
		p.Registrations = append(p.Registrations, m.registration(madeSession(n), listeners[n%len(listeners)], started, started))
	}
	if index == 0 {
		r, stopped := m.registration(madeAbsent, listeners[0], started, started), StopAnswer{Status: http.StatusOK, AnsweredAt: started.Add(time.Second), TookMS: 1}
		r.Topics = append(r.Topics, contracts.RoleTopicPrefix+madeRole)
		p.Registrations = append(p.Registrations, r)
		p.Stops = append(p.Stops, StopTranscript{SessionID: madeAbsent, ListenerInstance: listeners[0], ClientInstanceID: madeAbsent + "-made", StartedAt: started.Add(time.Second),
			RoleHandBacks: []RoleHandBack{{Role: madeRole, StopAnswer: stopped}}, Delete: stopped, Deleted: new(true)})
	}
	load.Lag[actionRegistration] = latencySummary(slices.Repeat([]float64{0.5}, len(p.Registrations)))
	for n := range madeMessages {
		session, stored := n%madeSessions, rampEnd.Add(time.Duration(n+1)*time.Second)
		p.Frames = append(p.Frames, FrameTranscript{SessionID: madeSession(session), ListenerInstance: listeners[session%len(listeners)], ReplyInbox: "_INBOX.made." + madeSession(session), ReplySubject: "_INBOX.made." + madeSession(session) + ".1",
			Subject: "notifications.team." + madeSession(session), StreamSeq: uint64(1000*index + n + 1), EventID: madeEventID(uint64(1000*index + n + 1)), StreamID: madeStreamID, Delivered: 1,
			StoredAt: stored, ReceivedAt: stored.Add(time.Millisecond), ReceiptAt: new(stored.Add(time.Millisecond)), AnswerWord: bus.RelayReplyDone, AnsweredAt: stored.Add(time.Millisecond)})
	}
	p.count(madeMessages)
	m.answers(&p)
	return p, nil
}

func madeTCPCounters(at time.Time, opened int64) TCPCounters {
	return TCPCounters{ReadAt: at, TCP: map[string]int64{"ActiveOpens": opened, "CurrEstab": 400, "RtoMin": 200}, TCPExt: map[string]int64{"DelayedACKs": 3 * opened}}
}

func (m *madeRecord) part(lines ...workloadEventLine) string {
	var data bytes.Buffer
	for _, line := range lines {
		data.Write(workloadRaw(line))
		data.WriteByte('\n')
	}
	name := fmt.Sprintf("events-%d.jsonl", len(m.record.EventParts))
	m.record.EventParts = append(m.record.EventParts, *m.put(name, data.Bytes()))
	return name
}

func (m *madeRecord) answer(p *PhaseRecord, kind string, id uint64, started time.Time) workloadAnswer {
	return workloadAnswer{RequestID: id, StartedAt: started, At: started.Add(time.Millisecond), Kind: kind, Status: "200", MS: 1, Phase: &p.Name, Step: p.Step, Window: "steady"}
}

func (m *madeRecord) published(p *PhaseRecord, id uint64) (workloadEventLine, AnswerSummary) {
	answer := m.answer(p, "publish", id, p.RampEndAt.Add(time.Minute))
	answer.Transport, answer.Status, answer.ScheduledAt = answerJetStream, answerPubAck, new(answer.StartedAt.Add(-time.Millisecond))
	last := p.StoredMessages[len(p.StoredMessages)-1]
	if p.UnfollowedStored[madeUnfollowed] > 0 {
		last.Subject, last.StreamSeq = madeUnfollowed, uint64(madeUnfollowedSeq+madeUnfollowedGap*len(m.phases))
	}
	answer.Subject, answer.StreamSeq = &last.Subject, &last.StreamSeq
	p.Load.Lag[actionMessage] = latencySummary([]float64{0.5})
	return workloadEventLine{answer.At, "request_answer", answer}, AnswerSummary{LatencySummary: latencySummary([]float64{1}), FromSchedule: new(latencySummary([]float64{2})), ByStatus: map[string]int{answerPubAck: 1}}
}

func (m *madeRecord) answers(p *PhaseRecord) {
	var lines []workloadEventLine
	for i, summary := range []struct {
		kind string
		to   *AnswerSummary
	}{{"send_direct", &p.Answers.SendDirect}, {"send_role", &p.Answers.SendRole}, {"webhook", &p.Answers.Webhook}} {
		answer := m.answer(p, summary.kind, uint64(i+1), p.RampEndAt.Add(time.Minute))
		lines = append(lines, workloadEventLine{answer.At, "request_answer", answer})
		*summary.to = AnswerSummary{LatencySummary: latencySummary([]float64{1}), ByStatus: map[string]int{"200": 1}}
	}
	published, publish := m.published(p, uint64(len(lines)+1))
	lines, p.Answers.Publish = append(lines, published), publish
	p.RequestAnswers = &ObservationParts{Parts: []string{m.part(lines...)}, Count: len(lines)}
}

func (m *madeRecord) registration(session, listener string, sent, answered time.Time) RegistrationTranscript {
	return m.resumed(RegistrationTranscript{SessionID: session, ListenerInstance: listener, ListenerAddr: "http://" + m.address(listener), At: answered, SentAt: sent,
		Topics: []string{"notifications.team." + session}, Status: http.StatusOK, RequestRecorded: true, ConsumerStart: 1, ClientInstanceID: session + "-made", DeliveryEpoch: session + "-made"})
}

// resumed has the client of the registration resume where it was: after the last message that it has
// answered so far, or before the start of its consumer, which it keeps.
func (m *madeRecord) resumed(r RegistrationTranscript) RegistrationTranscript {
	was := uint64(0)
	for _, p := range m.phases {
		for _, before := range p.Registrations {
			if before.SessionID == r.SessionID && before.SentAt.Before(r.SentAt) {
				r.ConsumerStart, was = before.ConsumerStart, max(was, before.ConsumerStart-1)
			}
		}
		for _, f := range p.Frames {
			if f.SessionID == r.SessionID && !f.AnsweredAt.After(r.SentAt) {
				was = max(was, f.StreamSeq)
			}
		}
	}
	if was > 0 {
		r.ResumePresent, r.ResumeSeq, r.ResumeStreamID = true, was, madeStreamID
	}
	return r
}

func (m *madeRecord) connectionNames(program RunProgram, generation RunGeneration) []string {
	build := m.record.Builds[slices.IndexFunc(m.record.Builds, func(b BuildResult) bool { return b.Program == program.Program && b.Drive == "" })]
	names := openedClientNames(program, generation, build.BeforeCounters)
	for i := range names {
		if len(build.Controls) == 0 {
			names[i] += clientVersion + cmp.Or(deref(build.Commit), madeVersion)
		}
	}
	return names
}

func (m *madeRecord) address(listener string) string {
	_, instance := m.run.generation(programListener, listener)
	return instance.Address
}

func (m *madeRecord) changes() RecipientChanges {
	changes := RecipientChanges{Follows: []FollowChange{}, Claims: slices.Clone(nonNilSlice(m.claims)), Absences: slices.Clone(nonNilSlice(m.away))}
	follows := map[string][]string{}
	for _, p := range m.phases {
		for _, r := range slices.SortedStableFunc(slices.Values(p.Registrations), func(a, b RegistrationTranscript) int { return a.SentAt.Compare(b.SentAt) }) {
			if slices.Equal(follows[r.SessionID], r.Topics) {
				continue
			}
			followed := follows[r.SessionID]
			follows[r.SessionID] = r.Topics
			changes.Follows = append(changes.Follows, FollowChange{SessionID: r.SessionID, Change: ChangeFollow, Topics: r.Topics, AskedAt: r.SentAt, AnsweredAt: new(r.At)})
			for _, topic := range r.Topics {
				if role, named := strings.CutPrefix(topic, contracts.RoleTopicPrefix); named && !slices.Contains(followed, topic) {
					changes.Claims = append(changes.Claims, RoleClaim{Role: role, Change: ChangeClaim, SessionID: r.SessionID, AskedAt: r.At, AnsweredAt: new(r.At)})
				}
			}
		}
		for _, s := range p.Stops {
			for _, back := range s.RoleHandBacks {
				changes.Claims = append(changes.Claims, RoleClaim{Role: back.Role, Change: ChangeHandBack, SessionID: s.SessionID, AskedAt: s.StartedAt, AnsweredAt: new(back.AnsweredAt)})
			}
			changes.Follows = append(changes.Follows, FollowChange{SessionID: s.SessionID, Change: ChangeStop, Topics: []string{}, AskedAt: s.StartedAt, AnsweredAt: new(s.Delete.AnsweredAt)})
		}
	}
	return changes
}

func madeEventID(seq uint64) string { return fmt.Sprintf("made-%d", seq) }

func madeSession(n int) string { return fmt.Sprintf("load-session-%08d", n) }

func madeChanges() RecipientChanges {
	changes := RecipientChanges{Follows: []FollowChange{}, Claims: []RoleClaim{}, Absences: []SessionAbsence{{SessionID: madeAbsent, From: madeAt(0)}}}
	for n := range madeEventSessions {
		changes.Follows = append(changes.Follows, madeFollow(madeSession(n)))
	}
	changes.Follows = append(changes.Follows, madeFollow(madeAbsent))
	return changes
}

func madeFollow(session string) FollowChange {
	return FollowChange{SessionID: session, Change: ChangeFollow, Topics: []string{"notifications.team." + session}, AskedAt: madeAt(0), AnsweredAt: new(madeAt(time.Millisecond))}
}

func (p *PhaseRecord) count(deliveries int) {
	messages, control := map[uint64]StoredMessage{}, map[uint64]bool{}
	for _, m := range p.StoredMessages {
		control[m.StreamSeq] = m.Control
	}
	add := func(seq uint64, subject, event string, at time.Time) {
		messages[seq] = StoredMessage{StreamSeq: seq, Subject: subject, EventID: event, StoredAt: at, Control: control[seq], Bytes: madeMessageBytes}
	}
	for _, frame := range p.Frames {
		add(frame.StreamSeq, frame.Subject, frame.EventID, frame.StoredAt)
	}
	for _, missed := range slices.Concat(p.LostDeliveries, p.UndecidedDeliveries) {
		add(missed.StreamSeq, missed.Subject, madeEventID(missed.StreamSeq), missed.StoredAt)
	}
	last, at := uint64(0), p.RampEndAt
	for seq, message := range messages {
		last = max(last, seq)
		if message.StoredAt.After(at) {
			at = message.StoredAt
		}
	}
	for len(messages) < deliveries {
		last++
		add(last, "notifications.team."+madeAbsent, madeEventID(last), at)
	}
	families := slices.Sorted(maps.Keys(p.Load.StoredByFamily))
	p.StoredMessages = slices.SortedFunc(maps.Values(messages), func(a, b StoredMessage) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
	held := map[string]float64{}
	for i := range p.StoredMessages {
		if message := &p.StoredMessages[i]; !message.Control {
			for len(families) > 1 && held[families[0]] >= p.Load.StoredByFamily[families[0]].Stored {
				families = families[1:]
			}
			message.Family = families[0]
			held[families[0]]++
		}
	}
	p.countReads()
	p.UnfollowedStored = map[string]int{}
	p.Offered.StoredPerSByFamily = map[string]float64{}
	for family, stores := range p.Load.StoredByFamily {
		if unfollowed := int(stores.Stored - held[family]); unfollowed > 0 {
			p.UnfollowedStored[madeFamilySubject(family)] = unfollowed
		}
		p.Offered.StoredPerSByFamily[family] = stores.Stored / p.EndedAt.Sub(p.RampEndAt).Seconds()
	}
	p.Counts = new(p.recount(madeChanges(), madeSettle).summary)
	p.ServiceConsumers.Stored = p.Counts.Stored
	p.StreamBytesPerDelivered = StreamBytesPerDeliveredMessage(*p.StreamBytesRead, p.Counts.Delivered)
}

func madeFamilySubject(family string) string {
	switch family {
	case eventline.OtherFamily:
		return "notifications.made"
	case "agent": // in no form of a session's own lane, whose messages a phase lists
		return "notifications.agent.made.no.lane"
	}
	return "notifications." + strings.Replace(family, "envoy_", "envoy.", 1) + ".made"
}

func (p *PhaseRecord) countReads() {
	sessions, clients := map[string]bool{}, map[string]bool{}
	for _, r := range p.Registrations {
		if strings.HasPrefix(r.SessionID, harnessdrop.SessionPrefix) {
			sessions[r.SessionID] = true
		}
		if r.Status == http.StatusOK {
			clients[r.SessionID+" "+r.ClientInstanceID] = true
		}
	}
	p.Sessions.Started = max(0, len(sessions)-p.Sessions.Carried)
	for _, s := range p.Stops {
		if s.Delete.AnsweredAt.Before(p.RampEndAt) {
			delete(clients, s.SessionID+" "+s.ClientInstanceID)
		}
	}
	reads := StreamReads{Consumers: len(clients)}
	for _, f := range p.Frames {
		if !f.StoredAt.Before(p.RampEndAt) && f.StoredAt.Before(p.EndedAt) {
			reads.Deliveries++
			reads.Bytes += madeMessageBytes
		}
	}
	p.StreamReads[StreamReadSession], p.StreamBytesRead = reads, &reads.Bytes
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

func (m *madeRecord) step(owed owedStep, phase PhaseRecord) (StepRecord, error) {
	at := phase.EndedAt.Add(madeStepReads)
	var storing sync.Mutex
	collector := StepCollector{Now: func() time.Time { return at }, PublishAckSamples: []time.Duration{time.Millisecond}, FetchSamples: []time.Duration{time.Millisecond},
		CheckNoAuditSubscribers: m.run.Run.Audit == nil, ReadAuditSubscribers: true,
		Read: func(_ context.Context, server StepServer, path string) ([]byte, error) {
			return madeServer{name: server.Name, now: at, groups: int(50 * owed.factor), audited: m.run.Run.Audit != nil}.answer(path)
		},
		StoreRead: func(_ context.Context, server, path string, raw []byte) (ObjectRef, error) {
			storing.Lock()
			defer storing.Unlock()
			return *m.put(fmt.Sprintf("reads/%s-%d-%s-%s", owed.phase.Name, owed.index, server, readNameReplacer.Replace(path)), raw), nil
		}}
	for _, server := range jobServers {
		collector.Servers = append(collector.Servers, StepServer{Name: server, Accounts: clusterAccounts(m.run)})
	}
	return collector.Collect(context.Background(), owed.phase.Name, owed.index, owed.factor)
}

func (m *madeRecord) end(runID string) {
	last := m.phases[len(m.phases)-1].EndedAt
	stopped := last.Add(madeRunStop)
	cut, finished := stopped.Add(-3*time.Second), stopped.Add(time.Minute)
	var order []FinalizationStep
	for i, step := range finalizationOrder {
		at := finished
		if i < len(finalizationOrder)-1 {
			at = cut.Add(time.Duration(i) * 3 * time.Second)
		}
		order = append(order, FinalizationStep{Step: step, At: at})
	}
	var logs []ArtifactRef
	for _, server := range jobServers {
		logs = append(logs, ArtifactRef{Path: server + ".log", ObjectRef: *m.put("artifacts/"+server+".log", []byte(server+" is ready"))})
	}
	m.record = EndRecord{
		Schema: ResultsSchema, RunID: runID, Status: StatusComplete, Failures: []FailureRecord{},
		Attempt: AttemptRecord{PodUID: runID, StartedAt: madeAt(0), EndedAt: finished, DeadlineAt: finished.Add(time.Hour)},
		Job:     JobRecord{Namespace: "builds", Name: "envoy-harness-" + runID + "-00000", UID: runID, PodName: "envoy-harness-" + runID + "-00000-00000"},
		Run:     m.meta,
		Harness: HarnessMeta{Commit: m.run.Run.Harness.Commit, Controls: madePatches("", m.run.Run.Harness.Controls), LoadgenSHA256: sha256Hex([]byte("loadgen")), GoVersion: "go1.26.0",
			Prometheus: &HarnessPrometheus{Version: madePrometheusVersion, ArchiveSHA256: sha256Hex([]byte("prometheus"))}},
		Builds: []BuildResult{}, Execution: ExecutionRecord{Executor: m.run.Executor, Artifacts: logs}, LoadOffered: true,
		EventParts:   m.record.EventParts,
		Finalization: &FinalizationRecord{WorkloadCutAt: &cut, StopStartedAt: &stopped, BoundS: DefaultFinalizationBound.Seconds(), CompletedAt: &finished, Order: order},
	}
	for _, b := range m.run.Builds {
		build := BuildResult{Program: b.Program, Drive: b.Drive, Requested: b.request(), Tags: nonNilSlice(b.Tags), LDFlags: nonNilSlice(b.LDFlags), Flags: nonNilMap(b.Flags),
			Controls: madePatches("/work/src/harness/packages/envoy/loadtest/envoyload/", b.Controls), Settings: nonNilMap(b.Settings), BeforeCounters: b.BeforeCounters, RelayLogSetting: new(DefaultRelayLogSetting), BinarySHA256: new(sha256Hex([]byte(b.Program + b.Drive)))}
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
		refs = append(refs, PatchRef{Path: folder + path, SHA256: committedPatchSHA256(path)})
	}
	return refs
}

func (m *madeRecord) runs() error {
	started, cut := madeAt(madeFirstPhase), *m.record.Finalization.WorkloadCutAt
	stopped := cut.Add(2 * time.Second)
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
		instance := &name
		if kind == "harness" || kind == "nats_server" {
			instance = nil
		}
		m.processes = append(m.processes, R3Process{Name: name, Kind: kind, InstanceID: instance, MemorySource: processMemorySources[kind], ProcessResourceSummary: ProcessResourceSummary{
			PeakMemoryBytes: new(uint64(1 << 30)), EndMemoryBytes: new(uint64(1 << 29)), PeakCPUCores: new(0.5), EndCPUCores: new(0.1), CPUSeconds: new(12.0)}})
	}
	instances, programOf := startedGenerations(m.run)
	runs := map[string]bool{}
	for _, instance := range instances {
		program, generation := m.run.generation(programOf[instance], instance)
		machine := program.MachineID
		if program.Program == programDispatch {
			machine = cmp.Or(machine, programDispatch)
		}
		runs[program.Program] = true
		m.programs = append(m.programs, map[string]any{
			"program": program.Program, "mode": program.Mode, "measured": true, "instance_id": instance, "machine_id": machine, "edge": program.Edge,
			"address": generation.Address, "inbox_prefix": cmp.Or(generation.InboxPrefix, "_INBOX."+instance), "nats_user": cmp.Or(generation.NATSUser, instance), "account": AccountENVOY,
			"connection_names": m.connectionNames(program, generation), "pid": 40 + len(m.programs), "started_at": started, "ended_at": stopped, "build": program.Program, "r7_process_id": nil,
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
	streams := listedStreams(m.steps[len(m.steps)-1].Servers)
	for i, server := range jobServers {
		ports := workloadServerPorts(i)
		servers = append(servers, map[string]any{"name": server, "server_id": madeServerID(server), "client_port": ports.ClientPort, "monitor_port": ports.MonitorPort, "prof_port": ports.ProfPort})
	}
	for _, account := range clusterAccounts(m.run) {
		accounts = append(accounts, map[string]any{"name": account, "jetstream": account == AccountENVOY})
	}
	m.cluster = map[string]any{"nats_server_version": madeNATSVersion, "store_volume": natsStoreRates(madeStoreClass, m.run.Run.NATS.StoreGiB), "chart_archive": renderedChart(), "config_sha256": sha256Hex([]byte("nats.conf")),
		"servers": servers, "accounts": accounts, "streams": streams}
	m.consumer = R3ConsumerReads{IntervalS: 10, Reads: int(last.Sub(first)/(10*time.Second)) + 1, FirstAt: &first, LastAt: &last, MaxGapS: new(10.0), Streams: map[string]R3StreamReads{}}
	for _, s := range streams {
		m.consumer.Streams[s.Name] = R3StreamReads{Reads: m.consumer.Reads, FirstAt: &first, MostConsumers: 2}
	}

	m.evaluator.PrometheusVersion, m.evaluator.RulesSource, m.evaluator.RulesRendered, m.evaluator.RulesCommitted = madePrometheusVersion, rulesSourcePath, evaluatorRulesFile, rulesCommittedPath
	m.evaluator.Intervals = EvaluatorIntervals{ProbeScrapeS: 10, ListenerScrapeS: 60, DispatchScrapeS: 60, EvaluationS: 30, AlertReadS: 5}
	m.evaluator.Alerts, m.evaluator.ReadErrors = []ActiveAlert{}, []EvaluatorReadError{}
	m.evaluator.Reads = int(cut.Sub(started) / alertReadInterval)
	for _, instance := range instances {
		_, generation := m.run.generation(programOf[instance], instance)
		m.evaluator.Targets = append(m.evaluator.Targets, ScrapedTarget{ScrapePool: programOf[instance] + "-" + instance, ScrapeURL: "http://" + generation.Address + metricsPath,
			Scrapes: []TargetScrape{{At: started, Health: "up", ReadAt: started}}})
	}
	m.ends(cut, stopped)
	m.routes = []map[string]any{}
	for _, p := range m.run.Run.Programs {
		if !runs[p.Program] || len(p.Generations) == 0 || p.Program == programProbe {
			continue
		}
		for _, route := range probedRoutes(p.Program) {
			m.routes = append(m.routes, map[string]any{"build": p.Program, "method": route.Method, "path": route.Path, "status": http.StatusOK, "served": true, "not_served": false, "error": nil})
		}
	}
	return m.rules(started, runs)
}

func (m *madeRecord) ends(started, ended time.Time) {
	var listeners []map[string]any
	evidence := []EventEvidence{}
	for _, p := range m.programs {
		if p["program"] == programListener {
			listeners = append(listeners, map[string]any{"instance_id": p["instance_id"], "sigterm_at": started})
			evidence = append(evidence, EventEvidence{Kind: "process_wait", At: ended,
				Detail: string(workloadRaw(map[string]any{"instance_id": p["instance_id"], "exit_code": 0, "signal": "", "stdout_eof": true, "stderr_eof": true}))})
		}
	}
	for _, kind := range []string{"registration_transcripts", "recipient_transcripts"} {
		evidence = append(evidence, EventEvidence{Kind: kind, At: ended, Detail: "[]"})
	}
	m.endStop = map[string]any{"phase": nil, "at_s": 0, "started_at": started, "ended_at": ended, "params": map[string]any{}, "outcome": "made", "not_run_route": nil, "error": nil,
		"listeners": listeners, "evidence": evidence}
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

func madeSamples(at time.Time, p ProcessResourceSummary) []resourceSample {
	const interval = 10 * time.Second
	spent := func(cores *float64) time.Duration { return time.Duration(deref(cores) * float64(interval)) }
	first := time.Duration(deref(p.CPUSeconds)*float64(time.Second)) - spent(p.PeakCPUCores) - spent(p.EndCPUCores)
	busiest := first + spent(p.PeakCPUCores)
	last := busiest + spent(p.EndCPUCores)
	return []resourceSample{
		{At: at.Add(-2 * interval), Memory: deref(p.EndMemoryBytes), CPU: &first},
		{At: at.Add(-interval), Memory: deref(p.PeakMemoryBytes), CPU: &busiest},
		{At: at, Memory: deref(p.EndMemoryBytes), CPU: &last},
	}
}

func madeEventRows(s *LoadSections) ([]workloadEventLine, error) {
	var programs, processes []map[string]any
	var phases []jvPhase
	if err := errors.Join(json.Unmarshal(s.Programs, &programs), json.Unmarshal(s.Processes, &processes), json.Unmarshal(s.Phases, &phases)); err != nil {
		return nil, err
	}
	var rows []workloadEventLine
	at := madeAt(0)
	for _, p := range programs {
		rows = append(rows, workloadEventLine{at, processStartRow, p})
	}
	for _, p := range phases {
		at = p.EndedAt
		for _, c := range p.ServiceConsumers.Consumers {
			for i := range c.Samples {
				read := c.FirstReadAt
				if i > 0 {
					read = c.LastReadAt
				}
				info := jetstream.ConsumerInfo{Stream: bus.Stream, Name: c.Name, Created: c.Created, Config: jetstream.ConsumerConfig{Durable: c.Durable, FilterSubjects: c.FilterSubjects},
					Delivered: jetstream.SequenceInfo{Stream: c.MaxDeliveredStreamSeq}}
				rows = append(rows, workloadEventLine{read, consumersRow, consumerSampleRecord{ConsumerReadRecord: ConsumerReadRecord{At: read, StartedAt: read, Values: []*jetstream.ConsumerInfo{&info}}, Source: "api"}})
			}
		}
	}
	return append(rows, workloadEventLine{at, processSampleRow, processes}), nil
}

func madeStoredRows(s *LoadSections) ([]workloadEventLine, error) {
	var reads R3ConsumerReads
	var phases []PhaseMeasures
	var processes []R3Process
	var steps []StepRecord
	var routes any
	records := map[string]map[string][]any{}
	for _, section := range []struct {
		raw json.RawMessage
		to  any
	}{{s.ConsumerReads, &reads}, {s.Phases, &phases}, {s.Processes, &processes}, {s.Steps, &steps}, {s.Routes, &routes}} {
		if err := json.Unmarshal(section.raw, section.to); err != nil {
			return nil, err
		}
	}
	for name, raw := range map[string]json.RawMessage{"events": s.Events, "faults": s.Faults, "drives": s.Drives} {
		named := map[string][]any{}
		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, err
		}
		records[name] = named
	}
	if reads.FirstAt == nil || reads.LastAt == nil {
		return nil, errors.New("the consumer reads have no first or last read")
	}
	counts := make([]consumerCount, reads.Reads)
	for i := range counts {
		counts[i] = consumerCount{At: reads.FirstAt.Add(time.Duration(float64(i) * reads.IntervalS * float64(time.Second))), Missed: i > 0 && i <= reads.Missed, Consumers: map[string]int{}}
		if i > 0 {
			counts[i].GapS = reads.MaxGapS
		}
	}
	if len(counts) > 0 {
		counts[len(counts)-1].At = *reads.LastAt
	}
	for stream, read := range reads.Streams {
		for i := max(0, len(counts)-read.Reads); i < len(counts); i++ {
			if len(counts)-i == read.Reads && read.FirstAt != nil {
				counts[i].At = *read.FirstAt
			}
			counts[i].Consumers[stream] = read.MostConsumers
		}
	}
	at := *reads.LastAt
	var sequences []kvSequences
	for _, p := range phases {
		if p.Step == nil {
			return nil, fmt.Errorf("phase %s has no step", p.Name)
		}
		row := kvSequences{Phase: p.Name, Step: *p.Step, Elapsed: p.EndedAt.Sub(p.StartedAt), Buckets: map[string]kvSpan{}}
		for bucket, rate := range p.KVWritesPerS {
			row.Buckets[bucket] = kvSpan{First: 1, Last: 1 + uint64(math.Round(rate*row.Elapsed.Seconds()))}
		}
		sequences = append(sequences, row)
	}
	rows := []workloadEventLine{{at, routeProbeRow, routes}}
	for _, section := range slices.Sorted(maps.Keys(records)) {
		for _, name := range slices.Sorted(maps.Keys(records[section])) {
			for _, record := range records[section][name] {
				rows = append(rows, workloadEventLine{at, eventRow, record})
			}
		}
	}
	fetches := make([]stepFetches, len(steps))
	for i, s := range steps {
		fetches[i] = stepFetches{Phase: s.Phase, Step: s.Index, Took: []time.Duration{}}
		for range s.Fetch.Count {
			fetches[i].Took = append(fetches[i].Took, time.Duration(deref(s.Fetch.MaxMS)*float64(time.Millisecond)))
		}
	}
	sampled := make([]processSamples, len(processes))
	for i, p := range processes {
		sampled[i] = processSamples{Name: p.Name, Samples: madeSamples(at, p.ProcessResourceSummary)}
	}
	return append(rows, lastRows(at, counts, sequences, fetches, sampled)...), nil
}

func (m *madeRecord) finish() (*EndRecord, error) {
	sections := &LoadSections{}
	for _, section := range []struct {
		to    *json.RawMessage
		value any
	}{
		{&sections.Cluster, m.cluster}, {&sections.Programs, m.programs}, {&sections.ProgramsNotRun, []any{map[string]any{"program": programDispatch, "mode": redeliverWebhooksMode, "reason": redeliverWebhooksWhy}}}, {&sections.Routes, m.routes}, {&sections.NotRun, []any{}},
		{&sections.Phases, m.phases}, {&sections.Steps, m.steps}, {&sections.Recipients, m.changes()}, {&sections.ConsumerReads, m.consumer}, {&sections.Processes, m.processes},
		{&sections.Events, map[string]any{"run_end_stop": []any{m.endStop}}}, {&sections.Faults, map[string]any{}}, {&sections.Drives, map[string]any{}},
		{&sections.Evaluator, m.evaluator}, {&sections.Audit, m.audit},
	} {
		raw, err := json.Marshal(section.value)
		if err != nil {
			return nil, err
		}
		*section.to = raw
	}
	shown, err := madeEventRows(sections)
	if err != nil {
		return nil, err
	}
	m.part(shown...)
	rows, err := madeStoredRows(sections)
	if err != nil {
		return nil, err
	}
	sections.StoredRows = workloadRaw(ObservationParts{Parts: []string{m.part(rows...)}, Count: len(rows)})
	record := m.record
	record.LoadSections = sections
	record.Finalizers = slices.Clone(record.Finalizers)
	for i, f := range record.Finalizers {
		if f.Name == coreEvidenceName {
			record.Finalizers[i].Record = map[string]any{"builds": len(record.Builds), "event_parts": len(record.EventParts), "process_outputs": len(record.ProcessOutput), "problems": []any{}}
		}
	}
	return &record, nil
}
