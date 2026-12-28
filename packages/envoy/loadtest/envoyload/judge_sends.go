package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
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
	return actionMessage
}

// scheduled is whether the phase's load made the request. The corpus's replay sends each webhook of
// its phase, by a clock of its own.
func (p jvPhase) scheduled(s sentRequest) bool {
	return s.scheduled != nil && (p.ReplayRatePerS == nil || s.kind != actionWebhook)
}

func (p jvPhase) sentIssues(sent []sentRequest, copies map[uint64]StoredMessage) []string {
	return slices.Concat(p.lagIssues(sent), p.registrationIssues(), p.refusalIssues(sent), p.publishedIssues(sent), p.addressedIssues(sent, copies), p.tcpIssues())
}

func (p jvPhase) lagIssues(sent []sentRequest) []string {
	var issues issueList
	if p.Load == nil {
		return issues
	}
	began := map[string][]float64{actionMessage: nil, actionWebhook: nil}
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
		steady, held := p.Load.Steady[action]
		if whole := steady.Planned * float64(p.EndedAt.Sub(p.StartedAt)) / float64(p.EndedAt.Sub(p.RampEndAt)); held && (float64(lag.Count) < steady.Sent || float64(lag.Count) > whole*(1+loadShortfall)+1) {
			issues.addf("phase %s holds the lag of %d actions of the kind %s, and sent %g of them in its measured window alone, of %g planned", p.Name, lag.Count, action, steady.Sent, steady.Planned)
		}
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
	if sent < actions || p.undisturbed() && sent != actions {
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
	actions, roles, steadyRoles := map[string]map[string]float64{actionMessage: {}, actionWebhook: {}}, map[string]float64{}, 0.0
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
	for axis, refusals := range p.Load.Refused {
		if len(refusals.byStatus()) == 0 || axis != roleSendsAxis && len(refusals.Expected) > 0 {
			issues.addf("phase %s holds the refusals %s of %s, and the schedule means only role sends to be refused", p.Name, workloadRaw(refusals), axis)
		}
	}
	for axis, counts := range p.Load.Steady {
		if want := steadyRoles; axis == roleSendsAxis && p.undisturbed() && counts.ExpectedRefusals != want || axis == roleSendsAxis && counts.ExpectedRefusals > want || axis != roleSendsAxis && counts.ExpectedRefusals != 0 {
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
	to := map[string][]sentRequest{}
	for _, s := range sent {
		if s.kind == "send_direct" || s.kind == "send_role" {
			to[s.kind+" "+s.target] = append(to[s.kind+" "+s.target], s)
		}
	}
	for _, all := range to {
		slices.SortFunc(all, func(a, b sentRequest) int { return a.started.Compare(b.started) })
	}
	wrong := sessionFaults{}
	var last StoredMessage
	for _, m := range p.StoredMessages {
		wrong.note((m.StoredAt.Before(last.StoredAt) || m.StreamSeq <= last.StreamSeq) && p.Fault == nil, "messages out of the order in which the stream stored them", m.Subject, m.StoredAt)
		last = m
		session, direct := agentSubjectSession(m.Subject)
		origin, copied := copies[m.StreamSeq]
		wrong.note(m.Role != "" && !m.keptAs(origin, copied, p.undisturbed()) || m.Role == "" && !m.KeepUntil.IsZero(), "messages kept until another time than their role's window gives", m.Subject, m.StoredAt)
		wrong.note(copied && (m.Role != origin.Role || m.EventID != origin.EventID || m.SenderSession != origin.SenderSession), "forwards of another message than their kept copy", m.Subject, m.StoredAt)
		if !p.undisturbed() || m.Control || copied {
			continue
		}
		key := "send_role " + contracts.RoleTopicPrefix + m.Role
		if m.Role == "" {
			if key = "send_direct " + session; !direct {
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

func (m StoredMessage) keptAs(origin StoredMessage, copied, undisturbed bool) bool {
	// A copy carries when it was first kept in whole milliseconds.
	if copied {
		return m.KeepUntil.Sub(origin.KeepUntil).Abs() <= time.Millisecond
	}
	whole := m.StoredAt.Add(roleholder.KeptRoleWindow)
	return m.KeepUntil.Equal(whole) || !undisturbed && m.KeepUntil.After(m.StoredAt) && m.KeepUntil.Before(whole)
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
	return !slices.ContainsFunc(v.phases, func(p jvPhase) bool { return !p.undisturbed() })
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

func (v *judgeView) noteTopics(registered map[askedFollow]RegistrationTranscript, wrong sessionFaults) {
	changes := map[string][]FollowChange{}
	for _, c := range v.changes.Follows {
		changes[c.SessionID] = append(changes[c.SessionID], c)
	}
	handedBack := map[sessionRole]time.Time{}
	for _, c := range v.changes.Claims {
		key := sessionRole{c.SessionID, contracts.RoleTopicPrefix + c.Role}
		if first, known := handedBack[key]; c.Change == ChangeHandBack && (!known || c.AskedAt.Before(first)) {
			handedBack[key] = c.AskedAt
		}
	}
	registrations := map[string][]RegistrationTranscript{}
	for _, r := range registered {
		registrations[r.SessionID] = append(registrations[r.SessionID], r)
	}
	for session, all := range registrations {
		slices.SortFunc(all, func(a, b RegistrationTranscript) int { return a.SentAt.Compare(b.SentAt) })
		var followed []string
		sure, left := true, changes[session]
		// A role that its session handed back stays in what it follows and leaves its registrations.
		leaves := func(topics []string, at time.Time) bool {
			return slices.ContainsFunc(followed, func(topic string) bool {
				back, handed := handedBack[sessionRole{session, topic}]
				return !slices.Contains(topics, topic) && (!handed || back.After(at))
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
			wrong.note(sure && (leaves(r.Topics, r.At) || slices.ContainsFunc(r.Topics, func(topic string) bool { return !slices.Contains(followed, topic) })),
				"registrations of other topics than their session follows", session, r.SentAt)
		}
		advance(v.rec.Attempt.EndedAt)
	}
	for _, c := range v.changes.Follows {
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
