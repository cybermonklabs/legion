package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// callReadWithin is how long after a call's answer the driver writes down that it returned.
const callReadWithin = time.Second

type recordedSessions struct {
	Sessions
	registrations []RegistrationTranscript
	stops         []StopTranscript
}

func (s recordedSessions) SetAnswerPolicy(string, AnswerPolicy) error { return nil }

func (s recordedSessions) Registrations() []RegistrationTranscript { return s.registrations }

func (s recordedSessions) Stops() []StopTranscript { return s.stops }

// plantFault takes a planted fault through a phase as the driver does.
func plantFault(ctx context.Context, e *EventContext, event ScheduledEvent, cut faultCut) (EventRecord, error) {
	fault, err := startPlantedFault(e, event)
	if err != nil {
		return EventRecord{}, err
	}
	err = fault.arm(ctx)
	for _, act := range fault.acts(0) {
		err = errors.Join(err, act.Run(ctx))
	}
	err = errors.Join(err, fault.finalize(ctx, cut), fault.disarm())
	return fault.record(), err
}

func (v *judgeView) faultCut(p *jvPhase) (faultCut, error) {
	registrations, frames, err := p.transcripts()
	if err != nil {
		return faultCut{}, fmt.Errorf("the transcripts of phase %s do not read: %w", p.Name, err)
	}
	if v.changes == nil || p.Counts == nil || p.SettledAt == nil {
		return faultCut{}, fmt.Errorf("phase %s holds no counts, no settle or no follows and claims", p.Name)
	}
	return faultCut{Frames: frames, Registrations: registrations, Counts: *p.Counts, Lost: p.LostDeliveries, Away: v.changes.asOf(p.ComparisonCutAt).absences(),
		MeasuredFrom: p.RampEndAt, WorkloadStoppedAt: p.EndedAt, SettledAt: *p.SettledAt, ComparisonCutAt: p.ComparisonCutAt}, nil
}

// faultRecordIssues holds a planted fault's record to the one that its maker writes from the reads
// that the record and its phase hold. The times are the driver's own, so they are held to each other
// and to the phase.
func (v *judgeView) faultRecordIssues(ctx context.Context, name string, p *jvPhase, r jvFault, reads *FaultContext, cut faultCut) []string {
	e := &EventContext{Now: func() time.Time { return r.StartedAt }, Faults: reads}
	if name == "count_at_send" {
		specs, sessions, err := v.faultSessions(p, r)
		if err != nil {
			return []string{err.Error()}
		}
		e.SessionSpecs, e.Sessions = specs, sessions
	}
	made, err := plantFault(ctx, e, ScheduledEvent{Name: name, Phase: p.Name, Params: v.faultParams(p.Name)}, cut)
	if err != nil {
		return []string{fmt.Sprintf("its reads plant no %s: %v", name, err)}
	}
	issues := r.timeIssues(p)
	if len(made.Evidence) != len(r.Evidence) {
		issues.addf("it holds %d pieces of evidence, and its maker writes %d", len(r.Evidence), len(made.Evidence))
	}
	for i := range min(len(made.Evidence), len(r.Evidence)) {
		held, again := r.Evidence[i], made.Evidence[i]
		if held.Kind != again.Kind || held.Object != nil || !restated(held.Detail, json.RawMessage(again.Detail)) {
			issues.addf("its evidence %s is not what its maker writes from the record's reads", held.Kind)
		}
	}
	made.Evidence, made.EndedAt = r.Evidence, r.EndedAt
	made.Fields["boundaries"] = faultBoundaries{ArmedAt: r.Boundaries.ArmedAt, MeasuredFrom: &cut.MeasuredFrom, WorkloadStoppedAt: &cut.WorkloadStoppedAt, SettledAt: &cut.SettledAt,
		ComparisonCutAt: &cut.ComparisonCutAt, RemovedAt: r.Boundaries.RemovedAt}
	var again map[string]any
	if err := json.Unmarshal(workloadRaw(made), &again); err != nil {
		return append(issues, err.Error())
	}
	for _, field := range slices.Sorted(maps.Keys(mergedKeys(again, r.fields))) {
		want, written := again[field]
		held, holds := r.fields[field]
		if field != "evidence" && (written != holds || !sameJSON(held, want)) {
			issues.addf("its %s is not what its maker writes from the record's reads", field)
		}
	}
	return issues
}

func mergedKeys(a, b map[string]any) map[string]any {
	merged := maps.Clone(a)
	maps.Copy(merged, b)
	return merged
}

type actTime struct {
	what string
	at   *time.Time
}

func orderIssues(order []actTime) issueList {
	var issues issueList
	for i, now := range order {
		if now.at == nil {
			issues.addf("it does not say when it had %s", now.what)
			return issues
		}
		if i > 0 && now.at.Before(*order[i-1].at) {
			issues.addf("it had %s before %s", now.what, order[i-1].what)
		}
	}
	return issues
}

func (r jvFault) timeIssues(p *jvPhase) issueList {
	bounds := r.Boundaries
	issues := slices.Concat(orderIssues([]actTime{{"its phase prepared", &p.PreparedAt}, {"begun", &r.StartedAt}, {"its fault armed", bounds.ArmedAt}, {"its phase started", &p.StartedAt}}),
		orderIssues([]actTime{{"its comparison cut", &p.ComparisonCutAt}, {"its fault removed", bounds.RemovedAt}, {"the bound of its last reads", new(p.ComparisonCutAt.Add(faultFinalizeBound))}}))
	if r.EndedAt == nil || bounds.RemovedAt == nil || !r.EndedAt.Equal(*bounds.RemovedAt) {
		issues.addf("it did not end when its fault was removed")
	}
	order := []actTime{{"begun", &r.StartedAt}}
	for _, evidence := range r.Evidence {
		order = append(order, actTime{"its evidence " + evidence.Kind, &evidence.At})
	}
	return append(issues, orderIssues(append(order, actTime{"its fault removed", bounds.RemovedAt}))...)
}

func (v *judgeView) faultSessions(p *jvPhase, r jvFault) ([]SessionSpec, recordedSessions, error) {
	var away []string
	if err := r.Evidence.read("absent_sessions", &away); err != nil {
		return nil, recordedSessions{}, err
	}
	i := slices.IndexFunc(v.run.Phases, func(e EffectivePhase) bool { return e.Name == p.Name })
	if i < 0 || p.Step == nil || *p.Step < 0 || *p.Step >= len(v.run.Phases[i].Profiles) {
		return nil, recordedSessions{}, errors.New("it ran in no step of its run file")
	}
	registrations, _, err := p.transcripts()
	if err != nil {
		return nil, recordedSessions{}, err
	}
	var stops []StopTranscript
	if err := json.Unmarshal(p.Stops, &stops); err != nil {
		return nil, recordedSessions{}, err
	}
	specs := make([]SessionSpec, max(len(away), peakNear(v.run.Phases[i].Profiles[*p.Step].Axes.LiveSessions.Value)))
	for i := range min(len(away), len(specs)) {
		specs[i].ID = away[i]
	}
	return specs, recordedSessions{
		registrations: slices.DeleteFunc(slices.Clone(registrations), func(r2 RegistrationTranscript) bool { return r2.At.After(r.StartedAt) }),
		stops:         slices.DeleteFunc(stops, func(s StopTranscript) bool { return s.StartedAt.After(r.StartedAt) }),
	}, nil
}

func (v *judgeView) listenerPrograms() []jvProgram {
	return slices.DeleteFunc(slices.Clone(v.programs), func(p jvProgram) bool { return p.Program != programListener || p.Drive != "" })
}

func (v *judgeView) countReads(ctx context.Context, in *JudgeInput, p *jvPhase, r jvFault) (*FaultContext, []ListenerMetricsRead, []string) {
	var issues issueList
	reads := map[string][]ListenerMetricsRead{}
	for when, from := range map[string]time.Time{metricsBefore: r.StartedAt, metricsStart: p.RampEndAt, metricsAfter: p.EndedAt} {
		i := slices.IndexFunc(r.Evidence, func(evidence EventEvidence) bool { return evidence.Kind == "metrics_"+when })
		if i < 0 {
			issues.addf("it holds no metrics_%s evidence", when)
			continue
		}
		var held []ListenerMetricsRead
		if err := json.Unmarshal([]byte(r.Evidence[i].Detail), &held); err != nil {
			issues.addf("its metrics_%s evidence does not read: %v", when, err)
			continue
		}
		if err := readMetricsBodies(ctx, in, held); err != nil {
			issues.addf("%v", err)
		}
		order := []actTime{{"the time to read the counters " + when, &from}}
		for i := range held {
			order = append(order, actTime{"asked for the counters " + when, &held[i].AskedAt}, actTime{"read the counters " + when, &held[i].At})
		}
		issues = append(issues, orderIssues(append(order, actTime{"written the counters " + when, &r.Evidence[i].At}))...)
		reads[when] = held
	}
	listeners := v.listenerPrograms()
	for when, held := range reads {
		if !slices.EqualFunc(held, listeners, func(read ListenerMetricsRead, listener jvProgram) bool { return read.InstanceID == listener.InstanceID }) {
			issues.addf("its metrics_%s evidence is not one read of each listener", when)
		}
	}
	return &FaultContext{
		ReadListenerMetrics: func(_ context.Context, when string) ([]ListenerMetricsRead, error) { return reads[when], nil },
		CountAtSendBuild: func() (any, error) {
			instances := make([]string, len(listeners))
			for i, listener := range listeners {
				instances[i] = listener.InstanceID
			}
			return v.run.countAtSendBuilds(v.rec.Builds, instances)
		},
	}, reads[metricsAfter], issues
}

func (in *JudgeInput) countRecordIssues(ctx context.Context, v *judgeView, r jvFault) []string {
	const fault = "count_at_send"
	p := v.faultPhase(fault, r)
	if p == nil {
		return []string{"it names no phase that plants it"}
	}
	cut, err := v.faultCut(p)
	if err != nil {
		return []string{err.Error()}
	}
	reads, after, issues := v.countReads(ctx, in, p, r)
	cut.AfterMetrics = after
	return append(issues, v.faultRecordIssues(ctx, fault, p, r, reads, cut)...)
}

func (v *judgeView) dropReads(p *jvPhase, r jvFault, streamID string) *FaultContext {
	return &FaultContext{
		DropStreamID: func(context.Context) (string, error) { return streamID, nil },
		DropBuild: func(every int) (any, error) {
			processes := []dropProcess{}
			for _, listener := range v.listenerPrograms() {
				build, err := v.run.dropBuildOf(v.rec.Builds, listener.InstanceID, every)
				if err != nil {
					return processes, err
				}
				i := slices.IndexFunc(v.rec.ProcessOutput, func(o ProcessOutput) bool {
					return o.Program == listener.Program && o.InstanceID == listener.InstanceID
				})
				if i < 0 {
					return processes, fmt.Errorf("listener %s has no output", listener.InstanceID)
				}
				output := v.rec.ProcessOutput[i]
				processes = append(processes, dropProcess{InstanceID: listener.InstanceID, MachineID: deref(listener.MachineID), PID: deref(output.PID), StartedAt: output.StartedAt, Build: build})
			}
			return processes, nil
		},
		ReadListenerDiscards: func(context.Context) ([]StoredDiscard, error) {
			process, attempts := map[string]string{}, map[faultDeliveryKey]uint64{}
			for _, discard := range r.DiscardRecords {
				attempt := faultDeliveryKey{discard.SessionID, discard.StreamSeq}
				if attempts[attempt]++; discard.Delivered != attempts[attempt] {
					return nil, fmt.Errorf("the discard %d of message %d to session %s calls it delivery %d", attempts[attempt], discard.StreamSeq, discard.SessionID, discard.Delivered)
				}
				i := slices.IndexFunc(v.programs, func(program jvProgram) bool { return program.InstanceID == discard.InstanceID })
				if i < 0 || discard.MachineID != deref(v.programs[i].MachineID) {
					return nil, fmt.Errorf("a discard names listener %s on machine %s, which the run started none of", discard.InstanceID, discard.MachineID)
				}
				if known := process[discard.InstanceID]; known != "" && known != discard.ProcessID {
					return nil, fmt.Errorf("the discards of listener %s name two processes, and it ran as one", discard.InstanceID)
				}
				if process[discard.InstanceID] = discard.ProcessID; discard.At.Before(discard.StoredAt) || discard.At.After(*p.SettledAt) {
					return nil, fmt.Errorf("listener %s discarded message %d before it was stored or after the settle", discard.InstanceID, discard.StreamSeq)
				}
			}
			return r.DiscardRecords, nil
		},
	}
}

// wholeStoredIssues holds every message that the stream stored in a phase to the ones that its
// sessions follow, which the phase keeps, and to its count of the others by subject.
func (p jvPhase) wholeStoredIssues(stored []StoredMessage, sent []sentRequest) []string {
	var issues issueList
	followed := map[uint64]bool{}
	for _, m := range p.StoredMessages {
		followed[m.StreamSeq] = true
	}
	kept, others, bySeq := []StoredMessage{}, map[string]int{}, map[uint64]StoredMessage{}
	var last StoredMessage
	for _, m := range stored {
		if m.StreamSeq <= last.StreamSeq || m.StoredAt.Before(last.StoredAt) || m.StoredAt.Before(p.RampEndAt) || m.StoredAt.After(p.EndedAt) {
			issues.addf("message %d is out of the order or the window in which the stream stored them", m.StreamSeq)
		}
		last, bySeq[m.StreamSeq] = m, m
		if followed[m.StreamSeq] {
			kept = append(kept, m)
			continue
		}
		if m.Family != eventline.SubjectFamily(m.Subject) || m.Bytes <= 0 {
			issues.addf("message %d has another family than its subject %s, or no size", m.StreamSeq, m.Subject)
		}
		if m.Role != "" || m.RecipientKind != "" || m.SenderSession != "" && !slices.ContainsFunc(sent, func(s sentRequest) bool { return s.seq == m.StreamSeq }) {
			issues.addf("message %d on %s, which no session follows, names the role %q, the recipient %q and the sender %q", m.StreamSeq, m.Subject, m.Role, m.RecipientKind, m.SenderSession)
		}
		others[m.Subject]++
	}
	if !sameJSON(kept, p.StoredMessages) || !maps.Equal(others, p.UnfollowedStored) {
		issues.addf("its stored messages are not those of phase %s", p.Name)
	}
	for _, s := range sent {
		if m, held := bySeq[s.seq]; s.status == answerPubAck && !s.started.Before(p.RampEndAt) && s.answered.Before(p.EndedAt) && (!held || m.Subject != s.target || m.SenderSession != s.source) {
			issues.addf("message %d on %s is not the one whose storing its sender was told of", s.seq, s.target)
		}
	}
	return issues
}

func (s sentRequest) outcome() (string, int) {
	status, err := strconv.Atoi(s.status)
	switch {
	case err != nil:
		return "unknown", 0
	case status/100 == 2:
		return "accepted", 0
	}
	return "refused", status
}

type storeFaultReads struct {
	act           StoreFaultAct
	committed     StoreFaultCommitted
	registrations []RegistrationTranscript
	frames        []FrameTranscript
}

func (r storeFaultReads) context(name string) *FaultContext {
	injector := StoreFaultInjector{
		Steps:     []StoreFaultStep{{Run: func(_ context.Context, act *StoreFaultAct) error { *act = r.act; return nil }}},
		Committed: func(context.Context, StoreFaultAct) (StoreFaultCommitted, error) { return r.committed, nil },
	}
	faults := &FaultContext{}
	switch name {
	case "lost_publish_answer":
		faults.LosePublishAnswer = injector
	case "paused_former_holder":
		faults.PauseFormerHolder = injector
	case "role_transfer_unread_mail":
		faults.TransferUnreadMail = injector
	case "expired_or_restored_stream":
		faults.ExpireStream = injector
	}
	return faults
}

func (r storeFaultReads) order(name string, p *jvPhase, removed *time.Time) issueList {
	act := r.act
	claimRead := func(read *RoleClaimRead) *time.Time {
		if read == nil {
			return nil
		}
		return &read.At
	}
	order := []actTime{{"the window's start", &p.RampEndAt}, {"its act begun", &act.ActedAt}}
	then := func(what string, at *time.Time) { order = append(order, actTime{what, at}) }
	sends := func(list []FaultSend) {
		for i := range list {
			then(fmt.Sprintf("the answer to send %d", list[i].N), &list[i].At)
		}
	}
	var claimed *time.Time
	if act.Claim != nil {
		claimed = &act.Claim.At
	}
	switch name {
	case "lost_publish_answer":
		if status := act.ListenerStatus; status != nil {
			then("the publish forwarded", &status.ForwardedAt)
			then("the listener's answer", status.AnsweredAt)
			then("the sender cut", &status.CutAt)
		}
		sends(act.Sends)
	case "paused_former_holder":
		then("the role's holder read", claimRead(act.HoldersBefore))
		then("the former holder disconnected", act.DisconnectedAt)
		early := min(faultMessages, len(act.Sends))
		sends(act.Sends[:early])
		then("the role claimed", claimed)
		sends(act.Sends[early:])
		then("the former holder connected again", act.ReconnectedAt)
		then("the role's next holder read", claimRead(act.HoldersAfter))
	case "role_transfer_unread_mail":
		then("the role's holder read", claimRead(act.HoldersBefore))
		sends(act.Sends)
		var unread *time.Time
		if act.Unread != nil {
			unread = &act.Unread.At
		}
		then("the unread messages counted", unread)
		then("the role claimed", claimed)
		then("the role's next holder read", claimRead(act.HoldersAfter))
		then("the former holder's answers restored", act.PolicyRestoredAt)
	case "expired_or_restored_stream":
		then("the target disconnected", act.DisconnectedAt)
		sends(act.Sends)
		if act.Expiry != nil {
			then("the time to lower the stream's age", new(p.RampEndAt.Add(faultExpiryWait)))
			then("the stream's age lowered", &act.Expiry.LoweredAt)
			then("the stream read after that", &act.Expiry.ReadAt)
		}
		then("the target connected again", act.ReconnectedAt)
	}
	then("the window's end", &p.EndedAt)
	then("its comparison cut", &p.ComparisonCutAt)
	then("the committed messages read", &r.committed.At)
	if age := r.committed.MaxAge; age != nil {
		then("the stream's age read again", &age.At)
	}
	then("its fault removed", removed)
	return orderIssues(order)
}

func (r storeFaultReads) sendIssues(own []sentRequest) issueList {
	var issues issueList
	since := r.act.ActedAt
	for i, send := range r.act.Sends {
		made := slices.DeleteFunc(slices.Clone(own), func(s sentRequest) bool {
			return s.target != send.To || s.source != send.Session || s.started.Before(since) || s.answered.After(send.At)
		})
		since = send.At
		if len(made) != 1 {
			issues.addf("send %d from %s to %s is %d of the calls that the phase's answers hold", send.N, send.Session, send.To, len(made))
			continue
		}
		outcome, status := made[0].outcome()
		if send.N != i || send.Outcome != outcome || send.Status != status || (send.Error == "") != (outcome == "accepted") || send.At.Sub(made[0].answered) > callReadWithin {
			issues.addf("send %d reads %s %d %q at %s, and its call was %s at %s", send.N, send.Outcome, send.Status, send.Error, send.At.Format(time.RFC3339Nano), made[0].status, made[0].answered.Format(time.RFC3339Nano))
		}
	}
	return issues
}

// carriedIssues holds each stored message to the send whose text it carries: the stream stores the
// first of them before that send's answer, and later ones as copies.
func (r storeFaultReads) carriedIssues() issueList {
	var issues issueList
	first := map[int]bool{}
	for _, m := range r.act.Stored {
		if m.Send == nil || *m.Send < 0 || *m.Send >= len(r.act.Sends) {
			issues.addf("message %d carries the text of none of its %d sends", m.StreamSeq, len(r.act.Sends))
			continue
		}
		n, since := *m.Send, r.act.ActedAt
		if n > 0 {
			since = r.act.Sends[n-1].At
		}
		if !first[n] && (m.StoredAt.Before(since) || m.StoredAt.After(r.act.Sends[n].At)) {
			issues.addf("message %d carries the text of send %d, and was not stored during it", m.StreamSeq, n)
		}
		first[n] = true
	}
	for n, send := range r.act.Sends {
		if send.Outcome == "accepted" && !first[n] {
			issues.addf("no message carries the text of send %d, which was accepted", n)
		}
	}
	return issues
}

func (r storeFaultReads) storedIssues(name string, p *jvPhase, lastBefore uint64) issueList {
	stored, gone := map[uint64]StoredMessage{}, []uint64{}
	for _, m := range p.StoredMessages {
		stored[m.StreamSeq] = m
	}
	if r.act.Expiry != nil {
		gone = r.act.Expiry.Gone
	}
	issues := r.carriedIssues()
	last := r.act.Fence
	if first := slices.Concat(r.act.Stored, r.committed.Copies); r.act.Fence < lastBefore || len(first) > 0 && r.act.Fence >= first[0].StreamSeq {
		issues.addf("the stream's last sequence %d before its first send is not between %d, stored before it, and its first message", r.act.Fence, lastBefore)
	}
	for _, m := range r.act.Stored {
		if m.StreamSeq <= last {
			issues.addf("message %d is out of the order in which the stream stored them", m.StreamSeq)
		}
		last = m.StreamSeq
	}
	for _, m := range slices.Concat(r.act.Stored, r.committed.Copies) {
		if held, ok := stored[m.StreamSeq]; !ok || held.Subject != m.Subject || held.EventID != m.EventID || held.SenderSession != m.SenderSession || !held.StoredAt.Equal(m.StoredAt) {
			issues.addf("message %d is not the one that its phase holds", m.StreamSeq)
		}
	}
	if len(r.committed.Messages) != len(r.act.Stored) {
		issues.addf("it read %d committed messages again, and it stored %d", len(r.committed.Messages), len(r.act.Stored))
		return issues
	}
	for i, m := range r.act.Stored {
		want := FaultCommittedRead{StreamSeq: m.StreamSeq}
		if !slices.Contains(gone, m.StreamSeq) {
			want.Found, want.EventID = true, m.EventID
		}
		if r.committed.Messages[i] != want {
			issues.addf("its last read of message %d is not that message", m.StreamSeq)
		}
	}
	if name != "lost_publish_answer" {
		return issues
	}
	if answer := r.act.ListenerStatus; answer == nil || answer.Method != http.MethodPost || answer.Status != http.StatusOK || answer.AnswerBytes <= 0 {
		issues.addf("the listener's answer to its publish is not the one of a stored message")
	}
	return issues
}

func (v *judgeView) roleHolderAt(role string, at time.Time) string {
	holder := ""
	for _, claim := range v.changes.Claims {
		switch {
		case claim.Role != role || claim.AnsweredAt == nil || claim.AnsweredAt.After(at):
		case claim.Change == ChangeClaim:
			holder = claim.SessionID
		case claim.SessionID == holder:
			holder = ""
		}
	}
	return holder
}

func (v *judgeView) roleActIssues(name string, act StoreFaultAct) issueList {
	var issues issueList
	before, after, claim := act.HoldersBefore, act.HoldersAfter, act.Claim
	if before == nil || after == nil || claim == nil {
		issues.addf("it does not hold the role's claim before and after its act")
		return issues
	}
	key, err := contracts.RoleClaimOf(act.Role)
	if err != nil {
		issues.addf("its role: %v", err)
	}
	for _, read := range []*RoleClaimRead{before, after} {
		if holder := v.roleHolderAt(act.Role, read.At); read.Role != act.Role || read.Key != key.Key || !read.Found || read.Holder != holder {
			issues.addf("it read %s held by %q at %s, and the role's claims show %q", read.Role, read.Holder, read.At.Format(time.RFC3339Nano), holder)
		}
	}
	if !slices.ContainsFunc(v.changes.Claims, func(c RoleClaim) bool {
		return c.Role == claim.Role && c.SessionID == claim.Session && c.Change == ChangeClaim && c.AnsweredAt != nil && !c.AnsweredAt.After(claim.At) && claim.At.Sub(*c.AnsweredAt) <= callReadWithin
	}) {
		issues.addf("the role's claims show none of %s by %s at %s", claim.Role, claim.Session, claim.At.Format(time.RFC3339Nano))
	}
	if before.Holder != act.Target || after.Holder != claim.Session || claim.Role != act.Role || before.Revision == 0 || after.Revision <= before.Revision ||
		claim.FormerHolderDisconnected != (name == "paused_former_holder") {
		issues.addf("the role did not go from its target %s to %s by its claim", act.Target, claim.Session)
	}
	for _, send := range act.Sends {
		if send.To != contracts.RoleTopicPrefix+act.Role {
			issues.addf("send %d went to %s, not to its role %s", send.N, send.To, act.Role)
		}
	}
	return issues
}

// followedAt is what a session's last accepted registration before a time follows, with its own subject.
func (v *judgeView) followedAt(session string, at time.Time) []string {
	own := []string{contracts.AgentTopicPrefix + session}
	topics, last := own, time.Time{}
	for i := range v.phases {
		registrations, _, err := v.phases[i].transcripts()
		if err != nil {
			continue
		}
		for _, r := range registrations {
			if r.SessionID == session && r.Status == http.StatusOK && !r.At.After(at) && r.At.After(last) {
				topics, last = slices.Concat(own, r.Topics), r.At
			}
		}
	}
	return topics
}

func (v *judgeView) unreadIssues(act StoreFaultAct) issueList {
	var issues issueList
	read := act.Unread
	if read == nil {
		issues.addf("it did not count the unread messages of the former holder")
		return issues
	}
	consumer, _ := bus.SessionConsumerName(act.Target)
	unread, first := 0, uint64(0)
	for _, m := range act.Stored {
		if onAgentSubject(m.Subject, act.Target) && !m.StoredAt.After(read.At) {
			if unread++; first == 0 {
				first = m.StreamSeq
			}
		}
	}
	acknowledged := uint64(0)
	for i := range v.phases {
		_, frames, err := v.phases[i].transcripts()
		if err != nil {
			continue
		}
		for _, frame := range frames {
			if frame.SessionID == act.Target && frame.AnswerWord == bus.RelayReplyDone && frame.AnswerErr == "" && frame.AnsweredAt.Before(act.ActedAt) {
				acknowledged = max(acknowledged, frame.StreamSeq)
			}
		}
	}
	if act.PolicyRestoredAt == nil || act.HoldersBefore == nil || len(act.Sends) == 0 || !slices.ContainsFunc(v.changes.Absences, func(a SessionAbsence) bool {
		return a.SessionID == act.Target && !a.From.Before(act.HoldersBefore.At) && !a.From.After(act.Sends[0].At) && a.Until != nil && a.Until.After(read.At) && !a.Until.After(*act.PolicyRestoredAt)
	}) {
		issues.addf("the record holds no absence of %s while its answers were withheld", act.Target)
	}
	most, topics := 0, v.followedAt(act.Target, act.ActedAt)
	for i := range v.phases {
		most += countOf(v.phases[i].StoredMessages, func(m StoredMessage) bool {
			return m.StreamSeq > read.AckFloor && !m.StoredAt.After(read.At) && slices.ContainsFunc(topics, func(topic string) bool { return subjectMatches(topic, m.Subject) })
		})
	}
	if waiting := read.NumPending + uint64(max(0, read.NumAckPending)); waiting > uint64(most) {
		issues.addf("consumer %s of %s held %d messages above %d, and the stream stored %d for it", read.Consumer, read.Session, waiting, read.AckFloor, most)
	}
	if read.Session != act.Target || read.Consumer != consumer || read.Unread != unread || read.AckFloor < acknowledged || first > 0 && read.AckFloor >= first ||
		read.NumPending+uint64(max(0, read.NumAckPending)) < uint64(unread) {
		issues.addf("consumer %s of %s had %d unread messages above %d, %d of them pending and %d unacknowledged, and the phase shows %d above %d", read.Consumer, read.Session, read.Unread, read.AckFloor,
			read.NumPending, read.NumAckPending, unread, acknowledged)
	}
	return issues
}

// comebackIssues holds the target's way back to the first registration that it sent after the driver
// disconnected it.
func (r storeFaultReads) comebackIssues() issueList {
	var issues issueList
	act := r.act
	if act.DisconnectedAt == nil || act.ReconnectedAt == nil {
		return issues
	}
	var back *RegistrationTranscript
	for i, registration := range r.registrations {
		if registration.SessionID == act.Target && registration.SentAt.After(*act.DisconnectedAt) && (back == nil || registration.SentAt.Before(back.SentAt)) {
			back = &r.registrations[i]
		}
	}
	switch {
	case back == nil || back.At.After(*act.ReconnectedAt) || act.ReconnectedAt.Sub(back.At) > callReadWithin:
		issues.addf("%s did not register again when it says that it was connected again", act.Target)
	case act.Resume != nil && (!back.ResumePresent || back.ResumeSeq != act.Resume.Seq || back.ResumeStreamID != act.Resume.StreamID):
		issues.addf("%s came back from another position than it held", act.Target)
	}
	return issues
}

func (in *JudgeInput) expiryIssues(ctx context.Context, v *judgeView, p *jvPhase, r storeFaultReads) issueList {
	var issues issueList
	act, expiry, restored := r.act, r.act.Expiry, r.committed.MaxAge
	if expiry == nil || restored == nil || act.Resume == nil {
		issues.addf("it does not hold the stream's age before and after its act and the position of its target")
		return issues
	}
	for _, s := range v.steps {
		earlier := s.EndedAt.Before(expiry.LoweredAt)
		if !earlier && !(restored.Restored && s.Phase == p.Name) {
			continue
		}
		for _, stream := range in.streamDetails(ctx, s) {
			if stream.Name == bus.Stream && (stream.Config.MaxAge != expiry.MaxAgeBefore || stream.Config.Duplicates != expiry.DuplicatesBefore || earlier && stream.State.FirstSeq != expiry.FirstSeqBefore) {
				issues.addf("the stream kept %v, told duplicates for %v and began at %d before its act, and %s shows %v, %v and %d", expiry.MaxAgeBefore, expiry.DuplicatesBefore, expiry.FirstSeqBefore,
					stepName(s), stream.Config.MaxAge, stream.Config.Duplicates, stream.State.FirstSeq)
			}
		}
	}
	stored := make([]uint64, len(act.Stored))
	for i, m := range act.Stored {
		stored[i] = m.StreamSeq
	}
	if expiry.MaxAgeSet != faultExpiryAge || expiry.DuplicatesSet != min(expiry.DuplicatesBefore, faultExpiryAge) || !slices.Equal(slices.Sorted(slices.Values(slices.Concat(expiry.Gone, expiry.Remaining))), stored) ||
		len(expiry.Gone) > 0 && expiry.FirstSeqAfter <= slices.Max(expiry.Gone) {
		issues.addf("its lower age %v, with duplicates for %v, removed %v of its messages %v up to %d", expiry.MaxAgeSet, expiry.DuplicatesSet, expiry.Gone, stored, expiry.FirstSeqAfter)
	}
	for _, m := range p.StoredMessages {
		if m.StreamSeq < expiry.FirstSeqAfter && m.StoredAt.Add(expiry.MaxAgeSet).After(expiry.ReadAt) {
			issues.addf("message %d is before the stream's first %d, and its age kept it", m.StreamSeq, expiry.FirstSeqAfter)
			break
		}
	}
	if restored.BeforeS != expiry.MaxAgeBefore.Seconds() || restored.Restored != (restored.ReadS == restored.BeforeS) || restored.Reads < 1 {
		issues.addf("it says that the stream's age is back (%v), and it read %gs after %gs", restored.Restored, restored.ReadS, restored.BeforeS)
	}
	return issues
}

// storeFaultIssues holds what the steps of a store fault wrote down to the phase's own accounts of
// the same calls, messages, claims and registrations.
func (in *JudgeInput) storeFaultIssues(ctx context.Context, v *judgeView, name string, p *jvPhase, r jvFault, reads storeFaultReads) []string {
	act := reads.act
	lastBefore := uint64(0)
	var own []sentRequest
	for i := range v.phases {
		phase := &v.phases[i]
		answers := in.phaseAnswers(ctx, *phase)
		if phase.Name == p.Name {
			own = append(own, answers.own...)
		}
		for _, s := range slices.Concat(answers.sent, answers.own) {
			if s.answered.Before(act.ActedAt) {
				lastBefore = max(lastBefore, s.seq)
			}
		}
		for _, m := range phase.StoredMessages {
			if m.StoredAt.Before(act.ActedAt) {
				lastBefore = max(lastBefore, m.StreamSeq)
			}
		}
	}
	issues := slices.Concat(reads.order(name, p, r.Boundaries.RemovedAt), reads.sendIssues(own), reads.storedIssues(name, p, lastBefore), reads.comebackIssues())
	if want := faultMarker(name, v.run.Run.Seed, act.ActedAt); act.Marker != want {
		issues.addf("its messages carry %q, and a fault begun at %s marks them %q", act.Marker, act.ActedAt.Format(time.RFC3339Nano), want)
	}
	switch name {
	case "paused_former_holder", "role_transfer_unread_mail":
		issues = append(issues, v.roleActIssues(name, act)...)
		if name == "role_transfer_unread_mail" {
			issues = append(issues, v.unreadIssues(act)...)
		}
	default:
		for _, send := range act.Sends {
			if send.To != act.Target && !strings.HasSuffix(send.To, "."+act.Target) {
				issues.addf("send %d went to %s, not to its target %s", send.N, send.To, act.Target)
			}
		}
	}
	if name != "expired_or_restored_stream" {
		return issues
	}
	for _, lost := range p.LostDeliveries {
		if lost.SessionID != act.Target || act.Expiry == nil || !slices.Contains(act.Expiry.Gone, lost.StreamSeq) {
			issues.addf("its phase lost message %d to %s, which the fault did not remove", lost.StreamSeq, lost.SessionID)
		}
	}
	return append(issues, in.expiryIssues(ctx, v, p, reads)...)
}
