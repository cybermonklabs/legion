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
	"sync"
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
	route                                string
	seq                                  uint64
	scheduled                            *time.Time
	started, answered                    time.Time
}

func sentOf(answer workloadAnswer) sentRequest {
	target := map[string]*string{"send_direct": answer.SessionID, "send_role": answer.Topic, "publish": cmp.Or(answer.Subject, answer.Topic)}[answer.Kind]
	return sentRequest{kind: answer.Kind, target: deref(target), source: answer.SourceSession, status: answer.Status, window: answer.Window, route: deref(answer.Route), seq: deref(answer.StreamSeq),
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

func (p jvPhase) sentIssues(answers phaseAnswers, copies map[uint64]StoredMessage, roles *RecipientLedger) []string {
	sent, all := answers.sent, slices.Concat(answers.sent, answers.own)
	return slices.Concat(p.lagIssues(sent), p.refusalIssues(sent), p.publishedIssues(all), p.addressedIssues(all, copies, roles), p.tcpIssues())
}

// crossedIssues holds what a phase sent of each axis to what it planned. Only an action that started
// past an end of the steady window sets the two apart, and a row that names one counts only where the
// schedule, the lag of its kind and the stored requests bear it out.
func (in *JudgeInput) crossedIssues(p jvPhase, step owedStep, seed int64, sent []sentRequest, failed []LoadError) []string {
	var issues issueList
	unsent, err := p.unsent(step, seed, failed)
	if err != nil {
		issues.addf("phase %s names actions of a schedule that cannot be built: %v", p.Name, err)
	}
	minute := func(at time.Time) time.Duration {
		return steadyMinute(step.ramp, step.ramp+step.duration, at.Sub(p.StartedAt))
	}
	came := map[string]float64{}
	var crossed crossedLoad
	if len(p.Load.Crossed) > 0 {
		sent = slices.Clone(sent)
		crossed = cached(in.cache, "crossed actions", inputOf(p.Name, step.profile.Version, step.profile.Axes, seed, step.ramp, step.duration, step.phase.ReplayRatePerS, p.StartedAt, p.Load, p.Events, p.Fault, unsent.kinds), func() crossedLoad {
			return p.crossedLoad(step, seed, unsent.kinds)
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
		least := want - unsent.axes[axis]
		if axis != "burst" { // the busiest minute need not be one in which an action was not sent
			want = least
		}
		// An event keeps some of the load from being sent, a route that no build serves all of its own, and
		// a step that falls behind what it never began, for which it is no load point.
		short := !p.undisturbed() || p.Fault != nil || p.Load.NotServed[axis] > 0 || p.Load.NotStarted > 0
		if c.Sent > want || c.Sent < least && !short {
			issues.addf("phase %s sent %g of %s, and planned %g, which the actions that it names past the end of their minute make %g", p.Name, c.Sent, axis, c.Planned, want)
		}
	}
	return issues
}

const actionProfileSettle = "profile_settle"

// unsentLoad is what a phase planned and did not send, since the action that it depends on was refused:
// how much of each axis in the steady window, and how many actions of each kind.
type unsentLoad struct {
	axes  map[string]float64
	kinds map[string]int
}

func (p jvPhase) unsent(step owedStep, seed int64, failed []LoadError) (unsentLoad, error) {
	load, due := unsentLoad{axes: map[string]float64{}, kinds: map[string]int{}}, map[string]int{}
	key := func(kind string, at time.Duration) string { return kind + " " + at.String() }
	for _, f := range failed {
		if f.Cause != nil {
			due[key(f.Action, f.ScheduledAt.Sub(p.StartedAt))]++
			load.kinds[f.Action]++
		}
	}
	if len(due) == 0 {
		return load, nil
	}
	actions, err := step.actions(seed)
	if err != nil {
		return load, err
	}
	for _, action := range actions {
		at := key(action.kind, action.at)
		if due[at] == 0 {
			continue
		}
		due[at]--
		if steadyMinute(step.ramp, step.ramp+step.duration, action.at) >= 0 {
			for _, axis := range action.axes {
				load.axes[axis.axis] += axis.n
			}
		}
	}
	return load, nil
}

type crossedLoad struct {
	issues issueList
	burst  float64
}

// crossedLoad finds each row of an action that the step's schedule does not hold as the row says, and
// holds how many of its kind started to the schedule: a row could else stand for one that never did.
// The burst it gives is that of the busiest minute once each row has moved its action.
func (p jvPhase) crossedLoad(step owedStep, seed int64, unsent map[string]int) crossedLoad {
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
		if lag := p.Load.Lag[c.Action].Count; lag != counts[c.Action]-unsent[c.Action] && p.undisturbed() && p.Fault == nil {
			load.issues.addf("phase %s started %d actions of the kind %s, and its schedule holds %d, of which %d were not sent", p.Name, lag, c.Action, counts[c.Action], unsent[c.Action])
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
// each. An event makes others, and a session's start that was refused is made again by its action.
func (v *judgeView) registrationIssues(p jvPhase, failed []LoadError) []string {
	var issues issueList
	registrations, _, err := p.transcripts()
	if err != nil || p.Load == nil {
		return issues
	}
	sent, actions := 0, 0
	for _, r := range registrations {
		if !r.KeepAlive && !r.SentAt.Before(p.StartedAt) && !v.startedAgain(r, failed) {
			sent++
		}
	}
	for _, action := range []string{actionRegistration, actionChurn, actionKeepClaim} {
		actions += p.Load.Lag[action].Count
	}
	for _, f := range failed {
		// A claim registers once its kept send is answered and its session gave up the topic that it exchanges.
		if f.Action == actionKeepClaim && f.Cause == nil && !slices.ContainsFunc(registrations, func(r RegistrationTranscript) bool {
			return !r.KeepAlive && r.SessionID == deref(f.SessionID) && !r.SentAt.Before(f.StartedAt) && !r.SentAt.After(f.EndedAt)
		}) {
			actions--
		}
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
	// A stored answer has one word for a call that got none, and its refusal says why it got none.
	answered := func(byStatus map[string]float64) map[string]float64 {
		all := map[string]float64{}
		for status, n := range byStatus {
			if _, err := strconv.Atoi(status); err != nil {
				status = "no answer"
			}
			all[status] += n
		}
		return all
	}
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
		if held := p.Load.RefusedActions[action].byStatus(); p.undisturbed() && !maps.Equal(answered(held), answered(actions[action])) {
			issues.addf("phase %s says that the system refused %v actions of the kind %s, and its stored answers show %v", p.Name, held, action, actions[action])
		}
	}
	if held := p.Load.Refused[roleSendsAxis].byStatus(); p.undisturbed() && !maps.Equal(answered(held), answered(roles)) {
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

func (p jvPhase) addressedIssues(sent []sentRequest, copies map[uint64]StoredMessage, roles *RecipientLedger) []string {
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
		wrong.note(m.controlWake() && (m.Subject != bus.LegionWakeTopic || m.SenderSession != "" || m.EventID == ""), "wakes of the harness's own messages on another subject, from a session or with no event id", m.Subject, m.StoredAt)
		// A drive or a planted fault stores some messages itself: with no request, and also a role's for a
		// session without it.
		staged := m.Control && p.undisturbed()
		holderSince := func(from time.Time) {
			wrong.note(m.Role != "" && direct && !staged && !mayHaveHeld(roles, m.Role, session, from, m.StoredAt), "messages to a role on the subject of a session that did not hold it", m.Subject, m.StoredAt)
		}
		if copied {
			holderSince(origin.StoredAt)
		}
		if staged || m.Control && m.CopyOf != 0 || copied || m.Family == "envoy_takeover" {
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
		open := slices.DeleteFunc(slices.Clone(all[max(0, at-objectReads):at]), func(s sentRequest) bool {
			return s.answered.Before(m.StoredAt) && (p.undisturbed() || !s.leftOpen() || m.StoredAt.Sub(s.answered) > changeWithin)
		})
		wrong.note(len(open) == 0, "messages that no stored request of the phase sent", m.Subject, m.StoredAt)
		from := m.StoredAt
		if len(open) > 0 {
			from = open[0].started
		}
		holderSince(from)
		wrong.note(len(open) > 0 && !slices.ContainsFunc(open, func(s sentRequest) bool { return s.source == m.SenderSession }), "messages from another sender than the request that sent them names", m.Subject, m.StoredAt)
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("phase %s holds %d %s, the first of %s", p.Name, wrong[what].count, what, wrong[what].first)
	}
	return issues
}

// mayHaveHeld says that the session may have held the role at some time between the two. The listener
// finds the holder first and stores after that, and nothing keeps the role from passing on in between.
func mayHaveHeld(roles *RecipientLedger, role, session string, from, until time.Time) bool {
	return roles.mayHold(role, session, from) || roles.mayHold(role, session, until) || slices.ContainsFunc(roles.claims[role], func(c *RoleClaim) bool {
		return c.Change == ChangeClaim && c.SessionID == session && c.AskedAt.After(from) && c.AskedAt.Before(until)
	})
}

// leftOpen says that the answer, or none, did not tell whether the stream took the message, which it can
// then still store.
func (s sentRequest) leftOpen() bool {
	status, err := strconv.Atoi(s.status)
	return err != nil && s.status != answerPubAck && s.status != answerFlushed || err == nil && status/100 == 5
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
	start    uint64
	read     uint64
	answered uint64    // the last message that it answered, or the one before its consumer's start
	first    time.Time // when its first accepted registration was sent
	last     time.Time // when its last accepted registration was sent
	topics   []string
}

// placeMovesWithin is how long after the time of an answer its client may move its place: the driver
// takes the time first, and then waits for the session's lock.
const placeMovesWithin = 100 * time.Millisecond

// resumes says that the registration resumes where its client was: after the last message that it had
// answered by then.
func (c *clientStart) resumes(r RegistrationTranscript, frames []FrameTranscript) bool {
	most := c.answered
	for _, f := range frames {
		if f.AnswerWord != bus.RelayReplyDone || f.AnswerErr != "" || f.ReceivedAt.Before(c.first) || f.AnsweredAt.After(r.SentAt) {
			continue
		}
		most = max(most, f.StreamSeq)
		if f.AnsweredAt.Before(r.SentAt.Add(-placeMovesWithin)) {
			c.answered = max(c.answered, f.StreamSeq)
		}
	}
	return r.ResumeSeq >= c.answered && r.ResumeSeq <= most && r.ResumePresent == (r.ResumeSeq > 0)
}

// readPositions is what the judge says of where each session's consumer started and each client
// resumed, with how many consumers a listener made again in each phase.
type readPositions struct {
	issues []string
	again  map[int]int
}

func (v *judgeView) quiet() bool {
	return !slices.ContainsFunc(v.phases, func(p jvPhase) bool { return !p.undisturbed() || p.registersMore() })
}

func (in *JudgeInput) readPositions(ctx context.Context, v *judgeView) *readPositions {
	if in.positions == nil {
		in.positions = in.newReadPositions(ctx, v)
	}
	return in.positions
}

// madeAgain names the steps in which a listener made the consumer of a running session again.
func (in *JudgeInput) madeAgain(ctx context.Context, v *judgeView) string {
	again := in.readPositions(ctx, v).again
	var said []string
	for _, i := range slices.Sorted(maps.Keys(again)) {
		said = append(said, fmt.Sprintf("%d in %s", again[i], stepKey(v.phases[i].Name, deref(v.phases[i].Step))))
	}
	if len(said) == 0 {
		return ""
	}
	return "; session consumers that a listener made again: " + strings.Join(said, ", ")
}

// consumerMadeAgain is the line of a listener that finds a running session without its consumer, after
// a delete that raced the session's return, and makes the consumer again.
const consumerMadeAgain = "listener created the consumer of a session the bucket holds a record for again"

func (in *JudgeInput) consumersMadeAgain(ctx context.Context) []DriveLogLine {
	var made []DriveLogLine
	for _, o := range in.Record.ProcessOutput {
		if o.Program != programListener {
			continue
		}
		lines, err := in.outputLines(ctx, o.refs(), func(line DriveLogLine) bool { return line.Msg == consumerMadeAgain })
		if err == nil { // without its output, no line of the listener shows that it made one again
			made = append(made, lines...)
		}
	}
	return made
}

const resumesElsewhere = "registrations that resume elsewhere than after the last message that their client answered"

func (in *JudgeInput) newReadPositions(ctx context.Context, v *judgeView) *readPositions {
	var issues issueList
	again := map[int]int{}
	made := sync.OnceValue(func() []DriveLogLine {
		return cached(in.cache, "consumers made again", workloadRaw(in.Record.ProcessOutput), func() []DriveLogLine { return in.consumersMadeAgain(ctx) })
	})
	var registrations []RegistrationTranscript
	var frames []FrameTranscript
	var placed []placedMessage
	var requests []sentRequest
	for _, p := range v.phases {
		r, f, err := p.transcripts()
		if err != nil {
			return &readPositions{issues: []string{err.Error()}}
		}
		registrations, frames = append(registrations, r...), append(frames, f...)
		for _, m := range p.StoredMessages {
			placed = append(placed, placedMessage{m.StreamSeq, m.StoredAt, m.StoredAt})
		}
		answers := in.phaseAnswers(ctx, p)
		for _, s := range answers.sent {
			if s.status == answerPubAck {
				placed = append(placed, placedMessage{s.seq, s.started, s.answered})
			}
		}
		requests = slices.Concat(requests, answers.sent, answers.own)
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
		key := sessionClient{r.SessionID, r.ClientInstanceID}
		client, known := clients[key]
		if r.Status != http.StatusOK {
			wrong.note(!cmp.Or(client, &clientStart{first: r.SentAt}).resumes(r, received[r.SessionID]), resumesElsewhere, r.SessionID, r.SentAt)
			wrong.note(r.ConsumerStart != 0, "refused registrations that start a consumer", r.SessionID, r.SentAt)
			continue
		}
		before, after := order.around(r.SentAt, r.At)
		if !known {
			client = &clientStart{start: r.ConsumerStart, read: r.ResumeSeq, first: r.SentAt}
			clients[key] = client
			// The listener starts a session that comes back after a stop where its own record of the session's reads ends.
			if start, back := starts[r.SessionID]; back {
				before = min(before, start-1)
			}
			starts[r.SessionID] = r.ConsumerStart
			wrong.note(r.ConsumerStart <= before || r.ConsumerStart > after, "consumers that start elsewhere than at their client's first registration", r.SessionID, r.SentAt)
		}
		all := received[r.SessionID]
		wrong.note(!client.resumes(r, all), resumesElsewhere, r.SessionID, r.SentAt)
		read := client.read
		for _, f := range all[:sort.Search(len(all), func(i int) bool { return all[i].ReceivedAt.After(r.SentAt) })] {
			read = max(read, f.StreamSeq)
		}
		if known {
			read = max(read, client.start-1)
			if !quiet {
				wrong.note(r.ConsumerStart < client.start || r.ConsumerStart > after, "registrations that start their client's consumer before its last start, or past the end of the stream", r.SessionID, r.SentAt)
				client.start, starts[r.SessionID] = r.ConsumerStart, r.ConsumerStart
			} else if r.ConsumerStart != client.start {
				var madeAt time.Time
				moved := slices.ContainsFunc(made(), func(line DriveLogLine) bool {
					at, err := line.at()
					madeAt = at
					return err == nil && line.Attrs["session_id"] == r.SessionID && line.Attrs["consumer_start"] == strconv.FormatUint(r.ConsumerStart, 10) && !at.Before(client.last) && !at.After(r.At)
				})
				wrong.note(!moved, "registrations that move the start of their client's consumer, which no listener says that it made again", r.SessionID, r.SentAt)
				wrong.note(moved && (v.storedFor(client.topics, read, r.ConsumerStart) || mayHaveMissed(requests, all, r.SessionID, client.topics, func(s sentRequest) bool {
					return !v.lists(s) && !s.started.After(madeAt) && order.mayLieBetween(s, read, r.ConsumerStart)
				})), "consumers made again past a message of their session", r.SessionID, r.SentAt)
				for i := len(v.phases) - 1; moved && i >= 0; i-- {
					if !v.phases[i].PreparedAt.After(r.SentAt) {
						again[i]++
						break
					}
				}
				// The session reads on from where its new consumer starts.
				client.start, starts[r.SessionID] = r.ConsumerStart, r.ConsumerStart
			}
		}
		client.read, client.last, client.topics = max(client.read, r.ResumeSeq), r.SentAt, r.Topics
		client.answered = max(client.answered, r.ResumeSeq, r.ConsumerStart-1)
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("the record holds %d %s, the first of %s", wrong[what].count, what, wrong[what].first)
	}
	return &readPositions{issues: issues, again: again}
}

// lists says that a phase lists what the request stored: it ran within the phase's measured window.
func (v *judgeView) lists(s sentRequest) bool {
	return slices.ContainsFunc(v.phases, func(p jvPhase) bool { return !s.started.Before(p.RampEndAt) && s.answered.Before(p.EndedAt) })
}

// webhookTopics begins each topic that the webhook's sender may be on: its line names a route, and no subject.
func (s sentRequest) webhookTopics() string {
	return "notifications." + strings.TrimPrefix(s.route, "/webhook/") + "."
}

// mayReach says that the request may have stored a message for the session, which followed the topics.
// Only a 4xx shows that nothing was stored: a listener answers 503 where the stream may hold the message.
func (s sentRequest) mayReach(session string, topics []string) bool {
	if status, err := strconv.Atoi(s.status); err == nil && status/100 == 4 {
		return false
	}
	switch s.kind {
	case "send_direct":
		return s.target == session
	case actionWebhook:
		return slices.ContainsFunc(topics, func(topic string) bool { return strings.HasPrefix(topic, s.webhookTopics()) })
	}
	return slices.ContainsFunc(topics, func(topic string) bool { return subjectMatches(topic, s.target) })
}

// shownBy says that the frame may be the session's receipt of what the request stored. A direct and a
// role message come on the session's own subject.
func (s sentRequest) shownBy(f FrameTranscript) bool {
	if s.seq > 0 {
		return f.StreamSeq == s.seq
	}
	if f.StoredAt.Before(s.started) || f.StoredAt.After(s.answered) {
		return false
	}
	switch s.kind {
	case "publish":
		return f.Subject == s.target
	case actionWebhook:
		return strings.HasPrefix(f.Subject, s.webhookTopics())
	}
	return f.Subject == contracts.AgentTopicPrefix+f.SessionID
}

// mayHaveMissed says that the session has no receipt of its own for each request that may have reached it
// at the time of one that lies between. Requests at one time can only be told apart by the count of
// their receipts, so one of them without a receipt leaves each of them unshown.
func mayHaveMissed(requests []sentRequest, frames []FrameTranscript, session string, topics []string, between func(sentRequest) bool) bool {
	requests = slices.DeleteFunc(slices.Clone(requests), func(s sentRequest) bool { return !s.mayReach(session, topics) })
	slices.SortFunc(requests, func(a, b sentRequest) int { return a.started.Compare(b.started) })
	for len(requests) > 0 {
		n, end := 1, requests[0].answered
		for ; n < len(requests) && !requests[n].started.After(end); n++ {
			if requests[n].answered.After(end) {
				end = requests[n].answered
			}
		}
		if slices.ContainsFunc(requests[:n], between) && !eachShown(requests[:n], frames) {
			return true
		}
		requests = requests[n:]
	}
	return false
}

// eachShown gives each request a receipt of its own: first where its sequence names it, then the
// earliest one left to the request that was answered first. A message that came twice is one receipt.
func eachShown(requests []sentRequest, frames []FrameTranscript) bool {
	requests, frames = slices.Clone(requests), slices.Clone(frames)
	slices.SortFunc(requests, func(a, b sentRequest) int {
		if (a.seq > 0) != (b.seq > 0) {
			return cmp.Compare(b.seq, a.seq)
		}
		return a.answered.Compare(b.answered)
	})
	slices.SortFunc(frames, func(a, b FrameTranscript) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
	frames = slices.CompactFunc(frames, func(a, b FrameTranscript) bool { return a.StreamSeq == b.StreamSeq })
	for _, s := range requests {
		i := slices.IndexFunc(frames, s.shownBy)
		if i < 0 {
			return false
		}
		frames = slices.Delete(frames, i, i+1)
	}
	return true
}

// mayLieBetween says that the request's message may have a sequence after the first and before the second.
func (o storedOrder) mayLieBetween(s sentRequest, first, second uint64) bool {
	before, after := o.around(s.started, s.answered)
	if s.seq > 0 {
		before, after = s.seq-1, s.seq+1
	}
	return max(before, first)+1 < min(after, second)
}

// storedFor says that a phase lists a message on one of the topics after the first sequence and
// before the second. A phase lists those of its measured window alone.
func (v *judgeView) storedFor(topics []string, after, before uint64) bool {
	return slices.ContainsFunc(v.phases, func(p jvPhase) bool {
		return slices.ContainsFunc(p.StoredMessages, func(m StoredMessage) bool {
			return m.StreamSeq > after && m.StreamSeq < before && slices.ContainsFunc(topics, func(topic string) bool { return subjectMatches(topic, m.Subject) })
		})
	})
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

// explained says that an event of the run, a drive or a planted fault names the refusal and ran at some
// time from when the call was due until it ended. What depended on a refused call was never made, so
// there the event ran at the time of the call that it depended on, which is one of the others.
func (v *judgeView) explained(failed LoadError, all []LoadError) bool {
	name := deref(failed.Event)
	if cause := failed.Cause; cause != nil {
		return slices.ContainsFunc(all, func(f LoadError) bool {
			return f.Cause == nil && f.Action == cause.Action && deref(f.Event) == name && !cause.StartedAt.Before(f.StartedAt) && !cause.EndedAt.After(f.EndedAt) && v.explained(f, all)
		})
	}
	due := failed.StartedAt
	if !failed.ScheduledAt.IsZero() && failed.ScheduledAt.Before(due) {
		due = failed.ScheduledAt
	}
	during := func(from time.Time, until *time.Time) bool {
		return until != nil && !failed.EndedAt.Before(from) && !due.After(*until)
	}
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
	phase := -1
	for i, p := range v.phases {
		if !p.PreparedAt.After(r.SentAt) {
			phase = i
		}
	}
	if phase < 0 {
		return false
	}
	p := v.phases[phase]
	// The stepped schedule goes past what the system may serve, so there a refusal is a result.
	result := func(f LoadError) bool {
		return f.Event == nil && v.stepped(p) && len(p.Events) == 0 && p.Fault == nil && p.Load != nil && p.Load.RefusedActions[f.Action].Unexplained[f.Status] > 0
	}
	return slices.ContainsFunc(failed, func(f LoadError) bool { return f.shownBy(r) && (v.explained(f, failed) || result(f)) }) &&
		!slices.ContainsFunc(slices.Concat(p.LostDeliveries, p.UndecidedDeliveries), func(d LostDelivery) bool {
			return d.SessionID == r.SessionID || d.OwedTo == r.SessionID
		})
}

// stepped says that the phase is of the stepped schedule.
func (v *judgeView) stepped(p jvPhase) bool {
	return slices.ContainsFunc(v.run.Run.Phases, func(phase RunPhase) bool { return phase.Name == p.Name && len(phase.Steps) > 0 })
}

// steppedRefusals names what the system refused in each step of a stepped schedule with no event to
// explain it, by kind and status, since no clause of such a run fails on it.
func (v *judgeView) steppedRefusals() string {
	var said []string
	steps := 0
	for _, p := range v.phases {
		if p.Load == nil || !v.stepped(p) {
			continue
		}
		steps++
		var refused []string
		for _, action := range slices.Sorted(maps.Keys(p.Load.RefusedActions)) {
			for _, status := range slices.Sorted(maps.Keys(p.Load.RefusedActions[action].Unexplained)) {
				refused = append(refused, fmt.Sprintf("%g %s (%s)", p.Load.RefusedActions[action].Unexplained[status], action, status))
			}
		}
		if len(refused) > 0 {
			said = append(said, fmt.Sprintf("step %s: %s", stepKey(p.Name, deref(p.Step)), strings.Join(refused, ", ")))
		}
	}
	switch {
	case steps == 0:
		return ""
	case len(said) == 0:
		return fmt.Sprintf("; in the %d step(s) of its schedule the system refused nothing that no event explains", steps)
	}
	return "; refusals that no event explains: " + strings.Join(said, "; ")
}

// startedAgain says that r is a session's refused start, which its action made again.
func (v *judgeView) startedAgain(r RegistrationTranscript, failed []LoadError) bool {
	if r.Status == http.StatusOK || v.changes == nil || !slices.ContainsFunc(failed, func(f LoadError) bool { return f.Action == actionChurn && f.shownBy(r) }) {
		return false
	}
	var left []FollowChange
	for _, c := range v.changes.Follows {
		if c.SessionID == r.SessionID && c.AskedAt.After(r.SentAt) {
			left = append(left, c)
		}
	}
	return v.refusedOnce(r, left, failed)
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
