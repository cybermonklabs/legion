package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/roleholder"
)

const roleSendsAxis = "role_sends_per_s"

// The kernel's TCP values that are no running count.
var tcpGauges = []string{"CurrEstab", "MaxConn", "RtoAlgorithm", "RtoMax", "RtoMin"}

type sentRequest struct {
	kind, target, source, status, window string
	seq                                  uint64
	scheduled                            *time.Time
	started, answered                    time.Time
}

func sentOf(answer workloadAnswer) sentRequest {
	target := map[string]*string{"send_direct": answer.SessionID, "send_role": answer.Topic, "publish": cmp.Or(answer.Subject, answer.Topic)}[answer.Kind]
	return sentRequest{kind: answer.Kind, target: deref(target), source: answer.SourceSession, status: answer.Status, window: answer.Window, seq: deref(answer.StreamSeq),
		scheduled: answer.ScheduledAt, started: answer.StartedAt, answered: answer.At}
}

func (s sentRequest) refused() bool {
	status, err := strconv.Atoi(s.status)
	if err != nil {
		return s.status != answerPubAck && s.status != answerFlushed
	}
	return status/100 != 2
}

func (s sentRequest) action() string {
	if s.kind == actionWebhook {
		return actionWebhook
	}
	role, named := strings.CutPrefix(s.target, contracts.RoleTopicPrefix+scheduleRolePrefix)
	if number, err := strconv.Atoi(role); named && err == nil && number >= firstConnectedRole {
		return actionRoleSend
	}
	return actionMessage
}

// scheduled is whether the phase's load made the request. The corpus's replay sends each webhook of
// its phase, by a clock of its own.
func (p jvPhase) scheduled(s sentRequest) bool {
	return s.scheduled != nil && (p.ReplayRatePerS == nil || s.kind != actionWebhook)
}

func (p jvPhase) sentIssues(answers phaseAnswers, copies map[uint64]StoredMessage) []string {
	sent := answers.sent
	return slices.Concat(p.lagIssues(sent), p.registrationIssues(), p.refusalIssues(sent), p.publishedIssues(sent), p.addressedIssues(slices.Concat(sent, answers.own), copies), p.tcpIssues())
}

// crossedIssues holds what a phase sent of each axis to what it planned. Only an action that started
// past an end of the steady window sets the two apart, and a row that names one counts only where the
// schedule, the lag of its kind and the stored requests bear it out.
func (in *JudgeInput) crossedIssues(p jvPhase, step owedStep, seed int64, sent []sentRequest) []string {
	var issues issueList
	minute := func(at time.Time) time.Duration {
		return steadyMinute(step.ramp, step.ramp+step.duration, at.Sub(p.StartedAt))
	}
	came := map[string]float64{}
	var crossed crossedLoad
	if len(p.Load.Crossed) > 0 {
		sent = slices.Clone(sent)
		crossed = cached(in.cache, "crossed actions", inputOf(p.Name, step.profile.Version, step.profile.Axes, seed, step.ramp, step.duration, step.phase.ReplayRatePerS, p.StartedAt, p.Load, p.Events, p.Fault), func() crossedLoad {
			return p.crossedLoad(step, seed)
		})
		issues = slices.Clone(crossed.issues)
	}
	if step.phase.ReplayRatePerS != nil {
		planned := cached(in.cache, "replayed schedule", inputOf(step.profile.Version, step.profile.Axes, seed, step.ramp, step.duration), func() map[string]float64 {
			actions, err := step.actions(seed)
			if err != nil {
				return nil
			}
			axes, _ := step.planned(actions)
			return axes
		})
		issues = append(issues, step.replayedIssues(p, planned, sent)...)
	}
	for _, c := range p.Load.Crossed {
		says := fmt.Sprintf("phase %s says that the %s due at %s started at %s", p.Name, c.Action, c.DueAt.Format(time.RFC3339Nano), c.StartedAt.Format(time.RFC3339Nano))
		due, started := minute(c.DueAt), minute(c.StartedAt)
		latest, late := p.Load.Lag[c.Action].MaxMS, float64(c.StartedAt.Sub(c.DueAt))/float64(time.Millisecond)
		if due == started || late <= 0 {
			issues.addf("%s, which is no later minute of its window", says)
		}
		if latest == nil || late > *latest+1e-6 {
			issues.addf("%s, later than the latest of its kind, %s", says, workloadRaw(latest))
		}
		if slices.Contains([]string{actionMessage, actionRoleSend, actionWebhook}, c.Action) {
			i := slices.IndexFunc(sent, func(s sentRequest) bool {
				return p.scheduled(s) && s.action() == c.Action && s.scheduled.Equal(c.DueAt) && !s.started.Before(c.StartedAt) && minute(s.started) == started
			})
			if i < 0 {
				issues.addf("%s, and no stored request shows it", says)
			} else {
				sent = slices.Delete(sent, i, i+1)
			}
		}
		for axis, n := range c.Axes {
			if due < 0 {
				came[axis] += n
			} else if started < 0 {
				came[axis] -= n
			}
		}
	}
	for _, axis := range slices.Sorted(maps.Keys(p.Load.Steady)) {
		c := p.Load.Steady[axis]
		if axis == "live_sessions" || axis == "roles_held" {
			continue
		}
		want := c.Planned + came[axis]
		if axis == "burst" && len(p.Load.Crossed) > 0 {
			want = crossed.burst
		}
		// An event keeps some of the load from being sent, a route that no build serves all of its own, and
		// a step that falls behind what it never began, for which it is no load point.
		short := !p.undisturbed() || p.Fault != nil || p.Load.NotServed[axis] > 0 || p.Load.NotStarted > 0
		if c.Sent > want || c.Sent < want && !short {
			issues.addf("phase %s sent %g of %s, and planned %g, which the actions that it names past the end of their minute make %g", p.Name, c.Sent, axis, c.Planned, want)
		}
	}
	return issues
}

const actionProfileSettle = "profile_settle"

type crossedLoad struct {
	issues issueList
	burst  float64
}

// crossedLoad finds each row of an action that the step's schedule does not hold as the row says, and
// holds how many of its kind started to the schedule: a row could else stand for one that never did.
// The burst it gives is that of the busiest minute once each row has moved its action.
func (p jvPhase) crossedLoad(step owedStep, seed int64) crossedLoad {
	var load crossedLoad
	actions, err := step.actions(seed)
	if err != nil {
		load.issues.addf("phase %s names actions of a schedule that cannot be built: %v", p.Name, err)
		return load
	}
	row := func(kind string, due time.Duration, axes map[string]float64) string {
		return string(inputOf(kind, due, axes))
	}
	minute := func(at time.Time) time.Duration {
		return steadyMinute(step.ramp, step.ramp+step.duration, at.Sub(p.StartedAt))
	}
	named, counts, scheduled := map[time.Duration]bool{}, map[string]int{}, map[string]int{}
	for _, c := range p.Load.Crossed {
		named[c.DueAt.Sub(p.StartedAt)] = true
	}
	for _, action := range actions {
		counts[action.kind]++
		if named[action.at] {
			axes := map[string]float64{}
			for _, axis := range action.axes {
				axes[axis.axis] += axis.n
			}
			scheduled[row(action.kind, action.at, axes)]++
		}
	}
	_, minutes := step.planned(actions)
	for _, c := range p.Load.Crossed {
		key := row(c.Action, c.DueAt.Sub(p.StartedAt), c.Axes)
		if scheduled[key]--; scheduled[key] < 0 {
			load.issues.addf("phase %s names the %s due at %s with the axes %s, and its schedule holds no such action", p.Name, c.Action, c.DueAt.Format(time.RFC3339Nano), workloadRaw(c.Axes))
		}
		if lag := p.Load.Lag[c.Action].Count; lag != counts[c.Action] && p.undisturbed() && p.Fault == nil {
			load.issues.addf("phase %s started %d actions of the kind %s, and its schedule holds %d", p.Name, lag, c.Action, counts[c.Action])
		}
		if n := c.Axes["burst"]; n > 0 {
			minutes[minute(c.DueAt)] -= n
			minutes[minute(c.StartedAt)] += n
		}
	}
	delete(minutes, -1)
	for _, n := range minutes {
		load.burst = max(load.burst, n)
	}
	return load
}

func (p jvPhase) lagIssues(sent []sentRequest) []string {
	var issues issueList
	if p.Load == nil {
		return issues
	}
	began := map[string][]float64{actionMessage: nil, actionRoleSend: nil, actionWebhook: nil}
	for _, s := range sent {
		if p.scheduled(s) {
			began[s.action()] = append(began[s.action()], float64(s.started.Sub(*s.scheduled))/float64(time.Millisecond))
		}
	}
	// The scheduler reads its clock before the request reads its own, so no lag is above its request's.
	above := func(lag, row *float64) bool { return lag != nil && row != nil && *lag > *row+1e-6 }
	for _, action := range slices.Sorted(maps.Keys(began)) {
		lag, row := p.Load.Lag[action], latencySummary(began[action])
		if lag.Count != row.Count || above(lag.P50MS, row.P50MS) || above(lag.P99MS, row.P99MS) || above(lag.MaxMS, row.MaxMS) {
			issues.addf("phase %s says how late %d actions of the kind %s began, %s, and its %d stored requests show %s", p.Name, lag.Count, action, workloadRaw(lag), row.Count, workloadRaw(row))
		}
	}
	for _, action := range slices.Sorted(maps.Keys(p.Load.Lag)) {
		lag := p.Load.Lag[action]
		if !lag.sampled() || *lag.P50MS <= 0 || *lag.P99MS < *lag.P50MS || *lag.MaxMS < *lag.P99MS {
			issues.addf("phase %s holds the lag %s of the kind %s, which no actions can have", p.Name, workloadRaw(lag), action)
		}
		axis := action
		switch action {
		case actionQuestionMap:
			axis = questionMapAxis
		case actionChurn:
			axis = "session_starts_and_ends_per_min"
		}
		steady, held := p.Load.Steady[axis]
		if whole := steady.Planned * float64(p.EndedAt.Sub(p.StartedAt)) / float64(p.EndedAt.Sub(p.RampEndAt)); held && (float64(lag.Count) < steady.Sent || float64(lag.Count) > whole*(1+loadShortfall)+1) {
			issues.addf("phase %s holds the lag of %d actions of the kind %s, and sent %g of them in its measured window alone, of %g planned", p.Name, lag.Count, action, steady.Sent, steady.Planned)
		}
	}
	if asked := p.Load.Steady[questionMapAxis].Sent; asked > 0 && p.Load.Lag[actionQuestionMap].Count == 0 {
		issues.addf("phase %s sent %g question maps in its measured window, and holds the lag of none", p.Name, asked)
	}
	if n := p.Load.Lag[actionProfileSettle].Count; n != 1 {
		issues.addf("phase %s waited %d times for its load to settle, not once", p.Name, n)
	}
	return issues
}

// offeredRegistrationIssues holds the registrations that the phase offered, and their topics, to
// those that its schedule sent. A session's start and a claim of a kept role each offer one more.
func (p jvPhase) offeredRegistrationIssues() []string {
	var issues issueList
	offered := offeredOf(p)
	if p.Load == nil || offered.err != nil || !p.undisturbed() {
		return issues
	}
	seconds := p.EndedAt.Sub(p.RampEndAt).Seconds()
	sent, topics := p.Load.Steady["registrations_per_s"].Sent, p.Load.Steady["topics_per_session"].Sent
	if got := offered.measures.RegistrationsPerS * seconds; relDiff(got, sent) > loadShortfall {
		issues.addf("phase %s offered %g registrations, and its schedule sent %g", p.Name, got, sent)
	}
	if got := offered.measures.TopicsPerSession; sent > 0 && relDiff(got, topics/sent) > loadShortfall {
		issues.addf("phase %s offered %g topics in a registration, and its schedule sent %g", p.Name, got, topics/sent)
	}
	return issues
}

// registrationIssues holds the registrations of the phase's schedule to the actions that make one
// each. An event makes others.
func (p jvPhase) registrationIssues() []string {
	var issues issueList
	registrations, _, err := p.transcripts()
	if err != nil || p.Load == nil {
		return issues
	}
	sent, actions := 0, 0
	for _, r := range registrations {
		if !r.KeepAlive && !r.SentAt.Before(p.StartedAt) {
			sent++
		}
	}
	for _, action := range []string{actionRegistration, actionChurn, actionKeepClaim} {
		actions += p.Load.Lag[action].Count
	}
	if sent < actions || p.undisturbed() && !p.registersMore() && sent != actions {
		issues.addf("phase %s holds %d registrations that its schedule sent, and began %d actions that send one", p.Name, sent, actions)
	}
	return issues
}

func (r AxisRefusals) byStatus() map[string]float64 {
	all := map[string]float64{}
	for _, class := range []map[string]float64{r.Explained, r.Unexplained, r.Expected} {
		for status, n := range class {
			all[status] += n
		}
	}
	return all
}

func (p jvPhase) refusalIssues(sent []sentRequest) []string {
	var issues issueList
	if p.Load == nil {
		return issues
	}
	actions, roles, steadyRoles := map[string]map[string]float64{actionMessage: {}, actionRoleSend: {}, actionWebhook: {}}, map[string]float64{}, 0.0
	for _, s := range sent {
		if !p.scheduled(s) || !s.refused() {
			continue
		}
		actions[s.action()][s.status]++
		if s.kind == "send_role" {
			roles[s.status]++
			if s.window == "steady" {
				steadyRoles++
			}
		}
	}
	for _, action := range slices.Sorted(maps.Keys(actions)) {
		if held := p.Load.RefusedActions[action].byStatus(); p.undisturbed() && !maps.Equal(held, actions[action]) {
			issues.addf("phase %s says that the system refused %v actions of the kind %s, and its stored answers show %v", p.Name, held, action, actions[action])
		}
	}
	if held := p.Load.Refused[roleSendsAxis].byStatus(); p.undisturbed() && !maps.Equal(held, roles) {
		issues.addf("phase %s says that the system refused %v of its role sends, and its stored answers show %v", p.Name, held, roles)
	}
	expected := map[string]float64{}
	for _, refusals := range p.Load.RefusedActions {
		for status, n := range refusals.Expected {
			expected[status] += n
		}
	}
	if held := p.Load.Refused[roleSendsAxis]; !maps.Equal(held.Expected, expected) && len(held.Expected)+len(expected) > 0 {
		issues.addf("phase %s meant %v of its role sends to be refused, and %v of its actions", p.Name, held.Expected, expected)
	}
	for axis, refusals := range p.Load.Refused {
		if len(refusals.byStatus()) == 0 || axis != roleSendsAxis && len(refusals.Expected) > 0 {
			issues.addf("phase %s holds the refusals %s of %s, and the schedule means only role sends to be refused", p.Name, workloadRaw(refusals), axis)
		}
	}
	unmeant := p.Load.Refused[roleSendsAxis]
	unmeant.Expected = nil
	least := steadyRoles
	for _, n := range unmeant.byStatus() {
		least -= n
	}
	for axis, counts := range p.Load.Steady {
		if want := steadyRoles; axis == roleSendsAxis && counts.ExpectedRefusals < least || axis == roleSendsAxis && p.undisturbed() && counts.ExpectedRefusals != want || axis == roleSendsAxis && counts.ExpectedRefusals > want || axis != roleSendsAxis && counts.ExpectedRefusals != 0 {
			issues.addf("phase %s meant %g of %s to be refused in its measured window, and its stored answers show %g refused role sends", p.Name, counts.ExpectedRefusals, axis, want)
		}
	}
	return issues
}

func (p jvPhase) publishedIssues(sent []sentRequest) []string {
	var issues issueList
	stored := map[uint64]StoredMessage{}
	for _, m := range p.StoredMessages {
		stored[m.StreamSeq] = m
	}
	missing, first := 0, ""
	for _, s := range sent {
		if s.status != answerPubAck || s.started.Before(p.RampEndAt) || !s.answered.Before(p.EndedAt) {
			continue
		}
		if m, held := stored[s.seq]; held && (m.Subject != s.target || m.SenderSession != s.source) || !held && p.UnfollowedStored[s.target] == 0 {
			if missing++; missing == 1 {
				first = s.target
			}
		}
	}
	if missing > 0 {
		issues.addf("phase %s does not hold %d messages as its stored answers show that the stream took them, the first on %s", p.Name, missing, first)
	}
	return issues
}

func (p jvPhase) addressedIssues(sent []sentRequest, copies map[uint64]StoredMessage) []string {
	var issues issueList
	to, published := map[string][]sentRequest{}, map[sentFrom]bool{}
	for _, s := range sent {
		if s.kind == "publish" {
			published[sentFrom{s.target, s.source}] = true
		}
		if s.kind == "send_direct" || s.kind == "send_role" {
			to[s.kind+" "+s.target] = append(to[s.kind+" "+s.target], s)
		}
	}
	for _, all := range to {
		slices.SortFunc(all, func(a, b sentRequest) int { return a.started.Compare(b.started) })
	}
	wrong, held := sessionFaults{}, map[roleMessage][]StoredMessage{}
	var last StoredMessage
	for _, m := range p.StoredMessages {
		wrong.note((m.StoredAt.Before(last.StoredAt) || m.StreamSeq <= last.StreamSeq) && p.Fault == nil, "messages out of the order in which the stream stored them", m.Subject, m.StoredAt)
		last = m
		session, direct := agentSubjectSession(m.Subject)
		origin, copied := copies[m.StreamSeq]
		first, again := origin, copied
		if key := (roleMessage{m.Role, m.EventID}); m.Role != "" && !copied {
			// A frame that no listener can read has no id, and only its time names its copy.
			i := slices.IndexFunc(held[key], func(earlier StoredMessage) bool { return m.EventID != "" || m.keptAs(earlier, true) })
			if again = i >= 0; again {
				first = held[key][i]
			}
			held[key] = append(held[key], m)
		}
		wrong.note(m.Role != "" && !m.keptAs(first, again) || m.Role == "" && !m.KeepUntil.IsZero(), "messages kept until another time than their role's window gives", m.Subject, m.StoredAt)
		wrong.note(copied && (m.Role != origin.Role || m.EventID != origin.EventID || m.SenderSession != origin.SenderSession), "forwards of another message than their kept copy", m.Subject, m.StoredAt)
		if !p.undisturbed() || m.Control || copied || m.Family == "envoy_takeover" {
			continue
		}
		key := "send_role " + contracts.RoleTopicPrefix + m.Role
		if m.Role == "" {
			if key = "send_direct " + session; !direct {
				wrong.note(m.SenderSession != "" && !published[sentFrom{m.Subject, m.SenderSession}], "messages from a sender that no stored request names", m.Subject, m.StoredAt)
				continue
			}
		}
		all := to[key]
		at := sort.Search(len(all), func(i int) bool { return all[i].started.After(m.StoredAt) })
		open := slices.DeleteFunc(slices.Clone(all[max(0, at-objectReads):at]), func(s sentRequest) bool { return s.answered.Before(m.StoredAt) })
		wrong.note(len(open) == 0, "messages that no stored request of the phase sent", m.Subject, m.StoredAt)
		wrong.note(len(open) > 0 && !slices.ContainsFunc(open, func(s sentRequest) bool { return s.source == m.SenderSession }), "messages from another sender than the request that sent them names", m.Subject, m.StoredAt)
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("phase %s holds %d %s, the first of %s", p.Name, wrong[what].count, what, wrong[what].first)
	}
	return issues
}

type (
	sentFrom    struct{ subject, session string }
	roleMessage struct{ role, event string }
)

// keptAs holds a copy to the time that its message was first kept until, which the copy carries in
// whole milliseconds, and a first storing to the window that starts there.
func (m StoredMessage) keptAs(first StoredMessage, again bool) bool {
	if again {
		return m.KeepUntil.Sub(first.KeepUntil).Abs() <= time.Millisecond
	}
	return m.KeepUntil.Equal(m.StoredAt.Add(roleholder.KeptRoleWindow))
}

func (v *judgeView) forwardIssues() (map[uint64]StoredMessage, []string) {
	copies, stored := map[uint64]StoredMessage{}, map[uint64]StoredMessage{}
	for _, p := range v.phases {
		for _, m := range p.StoredMessages {
			stored[m.StreamSeq] = m
		}
	}
	wrong := sessionFaults{}
	for _, p := range v.phases {
		for _, m := range p.StoredMessages {
			for _, forward := range m.forwards() {
				copies[forward.StreamSeq] = m
				kept, held := stored[forward.StreamSeq]
				session, direct := agentSubjectSession(kept.Subject)
				within := !forward.StoredAt.Before(p.RampEndAt) && forward.StoredAt.Before(p.EndedAt)
				wrong.note(held && (!direct || session != forward.SessionID || !kept.StoredAt.Equal(forward.StoredAt)) || !held && within || forward.StoredAt.Before(m.StoredAt), "forwards that the stream did not store so", forward.SessionID, forward.StoredAt)
			}
		}
	}
	var issues issueList
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("the record holds %d %s, the first of %s", wrong[what].count, what, wrong[what].first)
	}
	return copies, issues
}

func (p jvPhase) tcpIssues() []string {
	var issues issueList
	read := p.TCPCounters
	if read == nil {
		issues.addf("phase %s holds no counters of the kernel's TCP", p.Name)
		return issues
	}
	if read.Start.Error != "" || read.End.Error != "" {
		issues.addf("phase %s read the kernel's TCP counters with the errors %q and %q", p.Name, read.Start.Error, read.End.Error)
	}
	if read.Start.ReadAt.Before(p.PreparedAt) || read.Start.ReadAt.After(p.StartedAt) || read.End.ReadAt.Before(p.EndedAt) || read.End.ReadAt.After(p.ComparisonCutAt) {
		issues.addf("phase %s read the kernel's TCP counters at %s and %s, not just before its schedule and just after", p.Name, read.Start.ReadAt, read.End.ReadAt)
	}
	for _, group := range []struct {
		name       string
		start, end map[string]int64
	}{{"Tcp", read.Start.TCP, read.End.TCP}, {"TcpExt", read.Start.TCPExt, read.End.TCPExt}} {
		if len(group.start) == 0 || !maps.EqualFunc(group.start, group.end, func(int64, int64) bool { return true }) {
			issues.addf("phase %s read %d counters of %s before its schedule and %d after it, or others", p.Name, len(group.start), group.name, len(group.end))
		}
		for _, name := range slices.Sorted(maps.Keys(group.start)) {
			start, end := group.start[name], group.end[name]
			if gauge := slices.Contains(tcpGauges, name); !gauge && (start < 0 || end < start) || gauge && name != "CurrEstab" && start != end || name == "CurrEstab" && (start <= 0 || end <= 0) {
				issues.addf("phase %s read the counter %s of %s as %d before its schedule and %d after it", p.Name, name, group.name, start, end)
			}
		}
	}
	return issues
}

type placedMessage struct {
	seq         uint64
	from, until time.Time
}

type clientStart struct {
	start uint64
	read  uint64
}

func (v *judgeView) quiet() bool {
	return !slices.ContainsFunc(v.phases, func(p jvPhase) bool { return !p.undisturbed() || p.registersMore() })
}

func (v *judgeView) positionIssues(answers []phaseAnswers) []string {
	var issues issueList
	var registrations []RegistrationTranscript
	var frames []FrameTranscript
	var placed []placedMessage
	for i, p := range v.phases {
		r, f, err := p.transcripts()
		if err != nil {
			return []string{err.Error()}
		}
		registrations, frames = append(registrations, r...), append(frames, f...)
		for _, m := range p.StoredMessages {
			placed = append(placed, placedMessage{m.StreamSeq, m.StoredAt, m.StoredAt})
		}
		for _, s := range answers[i].sent {
			if s.status == answerPubAck {
				placed = append(placed, placedMessage{s.seq, s.started, s.answered})
			}
		}
	}
	slices.SortStableFunc(registrations, func(a, b RegistrationTranscript) int { return a.SentAt.Compare(b.SentAt) })
	slices.SortStableFunc(frames, func(a, b FrameTranscript) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	received := map[string][]FrameTranscript{}
	for _, f := range frames {
		received[f.SessionID] = append(received[f.SessionID], f)
	}
	order := newStoredOrder(placed)
	quiet := v.quiet()
	wrong, clients, starts := sessionFaults{}, map[sessionClient]*clientStart{}, map[string]uint64{}
	v.noteListeners(registrations, frames, wrong)
	for _, r := range registrations {
		if r.Status != http.StatusOK {
			continue
		}
		key := sessionClient{r.SessionID, r.ClientInstanceID}
		client, known := clients[key]
		if !known {
			client = &clientStart{start: r.ConsumerStart, read: r.ResumeSeq}
			clients[key] = client
			before, after := order.around(r.SentAt, r.At)
			// The listener starts a session that comes back after a stop where its own record of the session's reads ends.
			if start, back := starts[r.SessionID]; back {
				before = min(before, start-1)
			}
			starts[r.SessionID] = r.ConsumerStart
			wrong.note(quiet && r.ResumePresent, "first registrations of a client that resume", r.SessionID, r.SentAt)
			wrong.note(quiet && (r.ConsumerStart <= before || r.ConsumerStart > after), "consumers that start elsewhere than at their client's first registration", r.SessionID, r.SentAt)
		}
		all := received[r.SessionID]
		read := client.read
		for _, f := range all[:sort.Search(len(all), func(i int) bool { return all[i].ReceivedAt.After(r.SentAt) })] {
			read = max(read, f.StreamSeq)
		}
		if known {
			read = max(read, client.start-1)
			wrong.note(quiet && r.ConsumerStart != client.start, "registrations that move the start of their client's consumer", r.SessionID, r.SentAt)
			wrong.note(quiet && r.ResumeSeq != read, "registrations that resume elsewhere than after the last message that their session read", r.SessionID, r.SentAt)
		}
		client.read = max(client.read, r.ResumeSeq)
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("the record holds %d %s, the first of %s", wrong[what].count, what, wrong[what].first)
	}
	return issues
}

// noteListeners holds the listener of each receipt and stop to the one that its session had
// registered at. Beside an event that ends a listener, one of an earlier listener can still come.
func (v *judgeView) noteListeners(registrations []RegistrationTranscript, frames []FrameTranscript, wrong sessionFaults) {
	registered := map[string][]RegistrationTranscript{}
	for _, r := range registrations {
		if r.Status == http.StatusOK {
			registered[r.SessionID] = append(registered[r.SessionID], r)
		}
	}
	note := func(what, session, listener string, at time.Time) {
		all := registered[session]
		by := all[:sort.Search(len(all), func(i int) bool { return all[i].SentAt.After(at) })]
		if len(by) > 0 && !slices.ContainsFunc(v.phases, func(p jvPhase) bool { return !p.undisturbed() }) {
			by = by[len(by)-1:]
		}
		wrong.note(!slices.ContainsFunc(by, func(r RegistrationTranscript) bool { return r.ListenerInstance == listener }), what, session, at)
	}
	for _, f := range frames {
		note("receipts from a listener that their session was not registered at", f.SessionID, f.ListenerInstance, f.ReceivedAt)
	}
	for _, p := range v.phases {
		var stops []StopTranscript
		if json.Unmarshal(p.Stops, &stops) != nil {
			continue
		}
		for _, s := range stops {
			note("stops at a listener that their session was not registered at", s.SessionID, s.ListenerInstance, s.StartedAt)
		}
	}
}

// changeWithin is longer than any call that changes what a session follows or holds: each call of the
// load has ten seconds, and a stop makes a few.
const changeWithin = time.Minute

// lastAnswers finds an answer to a change that came too late to be of its call: after the next change
// of the same session or role was asked for, or past any call's limit.
type lastAnswers map[string]time.Time

func (l lastAnswers) late(key string, asked time.Time, answered *time.Time) bool {
	before := l[key]
	l[key] = later(before, deref(answered))
	return asked.Before(before) || answered != nil && answered.Sub(asked) > changeWithin
}

// explained says that an event of the run, a drive or a planted fault names the refusal and ran while
// the call did.
func (v *judgeView) explained(failed LoadError) bool {
	during := func(from time.Time, until *time.Time) bool {
		return until != nil && !failed.EndedAt.Before(from) && !failed.StartedAt.After(*until)
	}
	name := deref(failed.Event)
	return slices.ContainsFunc(v.events[name], func(e jvEvent) bool { return during(e.StartedAt, e.EndedAt) }) ||
		slices.ContainsFunc(v.drives[name], func(d jvDrive) bool { return during(d.StartedAt, d.EndedAt) }) ||
		slices.ContainsFunc(v.faults[name], func(f jvFault) bool { return during(f.StartedAt, f.EndedAt) })
}

// refusedOnce says that a refused registration changed nothing that its session follows, so that it
// is not held to that (README, "The load and the events"). left are the session's later changes.
func (v *judgeView) refusedOnce(r RegistrationTranscript, left []FollowChange, failed []LoadError) bool {
	next := slices.IndexFunc(left, func(c FollowChange) bool { return c.Change == ChangeFollow })
	if r.Status == http.StatusOK || next < 0 || left[next].AnsweredAt == nil || !slices.Equal(r.Topics, left[next].Topics) {
		return false
	}
	if !slices.ContainsFunc(failed, func(f LoadError) bool { return f.shownBy(r) && v.explained(f) }) {
		return false
	}
	phase := -1
	for i, p := range v.phases {
		if !p.PreparedAt.After(r.SentAt) {
			phase = i
		}
	}
	return phase >= 0 && !slices.ContainsFunc(slices.Concat(v.phases[phase].LostDeliveries, v.phases[phase].UndecidedDeliveries), func(d LostDelivery) bool {
		return d.SessionID == r.SessionID || d.OwedTo == r.SessionID
	})
}

func (e LoadError) shownBy(r RegistrationTranscript) bool {
	return !r.KeepAlive && deref(e.SessionID) == r.SessionID && e.Status == strconv.Itoa(r.Status) && !e.StartedAt.After(r.SentAt) && !e.EndedAt.Before(r.At)
}

func (e LoadError) shownByStop(s StopTranscript) bool {
	refused := func(a StopAnswer) bool {
		return e.Status == strconv.Itoa(a.Status) && !e.EndedAt.Before(a.AnsweredAt)
	}
	return deref(e.SessionID) == s.SessionID && !e.StartedAt.After(s.StartedAt) &&
		(refused(s.Delete) || slices.ContainsFunc(s.RoleHandBacks, func(back RoleHandBack) bool { return refused(back.StopAnswer) }))
}

func (v *judgeView) noteTopics(registered map[askedFollow]RegistrationTranscript, failed []LoadError, wrong sessionFaults) {
	changes := map[string][]FollowChange{}
	for _, c := range v.changes.Follows {
		changes[c.SessionID] = append(changes[c.SessionID], c)
	}
	claims := map[sessionRole][]RoleClaim{}
	for _, c := range v.changes.Claims {
		key := sessionRole{c.SessionID, contracts.RoleTopicPrefix + c.Role}
		claims[key] = append(claims[key], c)
	}
	handedBack := func(key sessionRole, at time.Time) bool {
		back := false
		for _, c := range claims[key] {
			if !c.AskedAt.After(at) {
				back = c.Change == ChangeHandBack
			}
		}
		return back
	}
	registrations := map[string][]RegistrationTranscript{}
	for _, r := range registered {
		registrations[r.SessionID] = append(registrations[r.SessionID], r)
	}
	for session, all := range registrations {
		slices.SortFunc(all, func(a, b RegistrationTranscript) int { return a.SentAt.Compare(b.SentAt) })
		var followed []string
		sure, left := true, changes[session]
		// A role that its session handed back stays in what it follows, and leaves its registrations
		// until the session claims it again.
		leaves := func(topics []string, at time.Time) bool {
			return slices.ContainsFunc(followed, func(topic string) bool {
				return !slices.Contains(topics, topic) && !handedBack(sessionRole{session, topic}, at)
			})
		}
		advance := func(until time.Time) {
			for len(left) > 0 && !left[0].AskedAt.After(until) {
				c := left[0]
				left = left[1:]
				wrong.note(len(slices.Compact(slices.Sorted(slices.Values(c.Topics)))) != len(c.Topics), "changes that name a topic twice", session, c.AskedAt)
				if c.Change == ChangeUnfollow {
					wrong.note(sure && (len(c.Topics) == 0 || slices.ContainsFunc(c.Topics, func(topic string) bool { return !slices.Contains(followed, topic) })), "ends of a following that its session did not have", session, c.AskedAt)
					followed = slices.DeleteFunc(slices.Clone(followed), func(topic string) bool { return slices.Contains(c.Topics, topic) })
				} else {
					wrong.note(sure && c.Change == ChangeFollow && leaves(c.Topics, deref(c.AnsweredAt)), "registrations that leave out a topic whose following did not end", session, c.AskedAt)
					followed, sure = c.Topics, true
				}
				sure = sure && c.AnsweredAt != nil
			}
		}
		for _, r := range all {
			advance(r.SentAt)
			if v.refusedOnce(r, left, failed) {
				continue
			}
			wrong.note(sure && (leaves(r.Topics, r.At) || slices.ContainsFunc(r.Topics, func(topic string) bool { return !slices.Contains(followed, topic) })),
				"registrations of other topics than their session follows", session, r.SentAt)
		}
		advance(v.rec.Attempt.EndedAt)
	}
	answers := lastAnswers{}
	for _, c := range v.changes.Follows {
		wrong.note(answers.late(c.SessionID, c.AskedAt, c.AnsweredAt), "changes of what a session follows whose answer came after the next was asked for, or too late for a call", c.SessionID, c.AskedAt)
		wrong.note(c.AskedAt.Before(v.rec.Attempt.StartedAt) || c.AskedAt.After(v.rec.Attempt.EndedAt) || c.AnsweredAt != nil && (c.AnsweredAt.Before(c.AskedAt) || c.AnsweredAt.After(v.rec.Attempt.EndedAt)),
			"changes of what a session follows at no time of the attempt", c.SessionID, c.AskedAt)
	}
}

type storedOrder struct {
	byUntil, byFrom []placedMessage
}

func newStoredOrder(placed []placedMessage) storedOrder {
	o := storedOrder{byUntil: slices.Clone(placed), byFrom: placed}
	slices.SortFunc(o.byUntil, func(a, b placedMessage) int { return a.until.Compare(b.until) })
	for i := 1; i < len(o.byUntil); i++ {
		o.byUntil[i].seq = max(o.byUntil[i].seq, o.byUntil[i-1].seq)
	}
	slices.SortFunc(o.byFrom, func(a, b placedMessage) int { return a.from.Compare(b.from) })
	for i := len(o.byFrom) - 2; i >= 0; i-- {
		o.byFrom[i].seq = min(o.byFrom[i].seq, o.byFrom[i+1].seq)
	}
	return o
}

func (o storedOrder) around(sent, answered time.Time) (before, after uint64) {
	after = math.MaxUint64
	if i := sort.Search(len(o.byUntil), func(i int) bool { return !o.byUntil[i].until.Before(sent) }); i > 0 {
		before = o.byUntil[i-1].seq
	}
	if i := sort.Search(len(o.byFrom), func(i int) bool { return o.byFrom[i].from.After(answered) }); i < len(o.byFrom) {
		after = o.byFrom[i].seq
	}
	return before, after
}

func (in *JudgeInput) streamDetails(ctx context.Context, s StepRecord) []JszStreamDetail {
	var streams []JszStreamDetail
	for _, server := range s.Servers {
		for _, page := range in.stepReads(ctx, server).Pages {
			for _, account := range page.AccountDetails {
				streams = append(streams, account.Streams...)
			}
		}
	}
	return streams
}

func (in *JudgeInput) storedStreamID(ctx context.Context, v *judgeView) (string, error) {
	if len(v.steps) == 0 {
		return "", errors.New("the record holds no step")
	}
	for _, stream := range in.streamDetails(ctx, v.steps[len(v.steps)-1]) {
		if id := stream.Config.Metadata[bus.StreamIDMetadataKey]; stream.Name == bus.Stream && id != "" {
			return id, nil
		}
	}
	return "", errors.New("no stored /jsz answer of the last step names the stream's id")
}

func restated(detail string, value any) bool {
	var held, again any
	return json.Unmarshal([]byte(detail), &held) == nil && json.Unmarshal(workloadRaw(value), &again) == nil && sameJSON(held, again)
}
