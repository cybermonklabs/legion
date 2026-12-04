package listenerfake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// stoppedLastSeen is the last registration a session the listener holds no entry for reads as
// having, when its seed sets none - one known only by its record, and one whose record a test
// ended: fixed, since nothing about a session that is not running is live.
const stoppedLastSeen = 1762000000000

// The words of the answers below the real listener writes the same way (cmd/listener): its list
// refusal while a copy refills (writeListRefilling), the bus's 503 (writeBusUnavailable), the
// Legion agent registry's two refusals (legionAgentRegistry.serving, writeLegionAgentError), and
// the connection states a send answers (connection_probe.go).
const (
	refillingCode             = "refilling"
	refillingMessage          = "envoy: the agent list is refilling; try again in a moment"
	busUnanswered             = contracts.BusUnansweredPrefix + ": nats: no responders available"
	legionRegistryUnopened    = "envoy: the legion agent registry is unavailable: could not open the legion_agents bucket (a missing grant is the usual cause): nats: permissions violation for JetStream API"
	legionRegistryUnanswered  = "envoy: the legion agent registry did not answer: nats: no responders available"
	sendConnected             = "connected"
	sendStopped               = "stopped"
	sessionStopped            = "stopped"
	includeUnresponsive       = string(session.Unresponsive)
	includeStopped            = "stopped"
	claimRevisionOfASeedClaim = 1
)

// product answers a listener route Dispatch's client calls, but the send (send), and reports
// whether r named one. The caller holds f.mu.
func (f *Fake) product(r request) (reply, bool) {
	if r.Method != http.MethodGet && !(r.Method == http.MethodPost && r.path == "/v1/interests/unsubscribe") {
		return reply{}, false
	}
	switch {
	case r.path == "/v1/sessions":
		return f.listSessions(r), true
	case r.path == "/v1/interests/":
		return f.listInterests(r), true
	case r.path == "/v1/interests/unsubscribe":
		return f.unsubscribe(r), true
	case strings.HasPrefix(r.path, "/v1/interests/"):
		return f.readInterest(unescape(strings.TrimPrefix(r.path, "/v1/interests/"))), true
	case strings.HasPrefix(r.path, "/v1/roles/"):
		return f.lookUpRole(unescape(strings.TrimPrefix(r.path, "/v1/roles/"))), true
	case strings.HasPrefix(r.path, "/v1/sessions/"):
		escaped, named := strings.CutSuffix(strings.TrimPrefix(r.path, "/v1/sessions/"), "/successors")
		if !named || escaped == "" || strings.Contains(escaped, "/") {
			return reply{}, false
		}
		return successors(unescape(escaped)), true
	case strings.HasPrefix(r.path, "/v1/registry/"):
		return f.readRegistry(r, unescape(strings.TrimPrefix(r.path, "/v1/registry/"))), true
	case r.path == "/v1/legion/agents":
		return f.issueAgents(r), true
	case strings.HasPrefix(r.path, "/v1/legion/agents/roles/"):
		return f.roleAgents(unescape(strings.TrimPrefix(r.path, "/v1/legion/agents/roles/"))), true
	case strings.HasPrefix(r.path, "/v1/legion/agents/sessions/"):
		return f.agent(unescape(strings.TrimPrefix(r.path, "/v1/legion/agents/sessions/"))), true
	}
	return reply{}, false
}

// listSessions answers GET /v1/sessions: each seeded session the listener's list holds (isLive),
// and an unresponsive one only to a read that asks for it with include=unresponsive, each as
// sessionInfo writes it, every row seen at one moment.
func (f *Fake) listSessions(r request) reply {
	if refused, ok := f.listRefusal(); ok {
		return refused
	}
	now := f.now().UnixMilli()
	unresponsive := includes(r, includeUnresponsive)
	rows := []listenerwire.SessionInfo{}
	for _, seed := range f.state.sessions {
		if f.isLive(seed.SessionID) && (unresponsive || f.stateOf(seed.SessionID) == session.Live) {
			rows = append(rows, f.sessionInfo(seed, now))
		}
	}
	return reply{status: http.StatusOK, body: rows}
}

// listRefusal is the two list reads' answer while Lists names a state but ok: refilling, the real
// listener's 503 while its copy of a bucket cannot be served, with its code and Retry-After; and
// down, a 503 with no code, which no listener handler writes: it stands for a listener that does
// not answer behind its gateway, the outage Dispatch's client reads as unreachable
// (listenerwire.Outage).
func (f *Fake) listRefusal() (reply, bool) {
	switch f.state.lists {
	case listsRefilling:
		return reply{
			status:     http.StatusServiceUnavailable,
			body:       listenerwire.APIError{Code: refillingCode, Error: refillingMessage},
			retryAfter: fmt.Sprint(f.state.listsRetryAfter),
		}, true
	case listsDown:
		return reply{status: http.StatusServiceUnavailable, body: listenerwire.APIError{Error: busUnanswered}}, true
	}
	return reply{}, false
}

// sessionInfo is seed as the real listener's rows carry a registered session
// (listenerwire.SessionInfo): every member written, the seed's where it set one; the host the seed
// names, else its machine; topics the session's own agent subject beside those it seeded, as every
// registration the listener stores holds that subject; last_seen and updated_at the seed's
// heartbeat, else now; and the delivery of a session registered for its own consumer.
func (f *Fake) sessionInfo(seed SessionSeed, now int64) listenerwire.SessionInfo {
	lastSeen := seen(seed, now)
	return listenerwire.SessionInfo{
		SessionID:      seed.SessionID,
		State:          f.stateOf(seed.SessionID),
		MachineID:      seed.MachineID,
		Host:           cmp.Or(seed.Host, seed.MachineID),
		TmuxPlace:      seed.TmuxPlace,
		Dir:            seed.Dir,
		Port:           seed.Port,
		Title:          seed.Title,
		Capabilities:   orEmpty(seed.Capabilities),
		SelfSubscribed: true,
		Topics:         topicsOf(seed),
		Roles:          orEmpty(seed.Roles),
		UpdatedAt:      lastSeen,
		LastSeen:       lastSeen,
		Delivery:       session.DeliveryConsumer,
	}
}

// seen is seed's last registration: the one it was seeded with, else now. A seed that sets none
// means "live now", so it is stamped at every read rather than once at seeding, and a session
// seeded into a long-lived harness does not age.
func seen(seed SessionSeed, now int64) int64 {
	if seed.LastSeen != 0 {
		return seed.LastSeen
	}
	return now
}

// topicsOf is the topics a seeded session's record holds: its own agent subject and every topic
// it was seeded with, sorted and each once.
func topicsOf(seed SessionSeed) []string {
	return slices.Compact(slices.Sorted(slices.Values(append([]string{contracts.LegacyAgentSubject(seed.SessionID)}, seed.Topics...))))
}

// stateOf is the state the listener's record puts sessionID in: live unless a test said otherwise.
func (f *Fake) stateOf(sessionID string) listenerwire.SessionState {
	if state, ok := f.state.states[sessionID]; ok {
		return state
	}
	return session.Live
}

// isLive reports whether the listener names sessionID as running: its in-memory list holds it,
// its record has not ended, and it is not known only by its record. An unresponsive session is
// named too: it has missed its heartbeats, and it has not ended.
func (f *Fake) isLive(sessionID string) bool {
	return f.state.live[sessionID] && f.state.records[sessionID] != recordAbsent && !f.state.stopped[sessionID]
}

// seeded is the seed of sessionID, and whether the fake holds one.
func (f *Fake) seeded(sessionID string) (SessionSeed, bool) {
	for _, seed := range f.state.sessions {
		if seed.SessionID == sessionID {
			return seed, true
		}
	}
	return SessionSeed{}, false
}

// includes reports whether the include selector names value, as the real listener reads it: a
// comma-separated list, an unknown value ignored rather than refused.
func includes(r request, value string) bool {
	return slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), value)
}

// lookUpRole answers GET /v1/roles/<role> as the real listener's role lookup does: the first
// seeded session the listener's list holds that lists the role is its holder. A role no such
// session lists is 404 unclaimed; a holder whose record reads unresponsive is the 404 of a lapsed
// holder, whatever the read's include selector, since the real lookup resolves the holder by its
// record's state alone (roles.ResolveHolder) and releases nothing (claim_released false); and a
// live holder is 200 listenerwire.RoleHolder. A seeded holder's claim reads at revision 1, and a
// role no session lists at revision 0, the revision of a role no record claims.
func (f *Fake) lookUpRole(role string) reply {
	holder, ok := f.liveHolder(role)
	if !ok {
		return reply{status: http.StatusNotFound, body: listenerwire.RoleRefusal{
			Error:  "no holder for role " + role,
			Reason: roleholder.Unclaimed,
		}}
	}
	lastSeen := seen(holder, f.now().UnixMilli())
	if state := f.stateOf(holder.SessionID); state != session.Live {
		released := false
		return reply{status: http.StatusNotFound, body: listenerwire.RoleRefusal{
			Error:         fmt.Sprintf("role %s holder %s lapsed; claim retained (last seen %d)", role, holder.SessionID, lastSeen),
			Reason:        roleholder.HolderLapsed,
			Holder:        holder.SessionID,
			HolderState:   state,
			ClaimRevision: claimRevisionOfASeedClaim,
			LastSeen:      &lastSeen,
			ClaimReleased: &released,
		}}
	}
	return reply{status: http.StatusOK, body: listenerwire.RoleHolder{
		Capabilities:  orEmpty(holder.Capabilities),
		ClaimRevision: claimRevisionOfASeedClaim,
		Dir:           holder.Dir,
		Holder:        holder.SessionID,
		HolderState:   session.Live,
		Host:          cmp.Or(holder.Host, holder.MachineID),
		LastSeen:      &lastSeen,
		MachineID:     holder.MachineID,
		Role:          role,
		Title:         holder.Title,
	}}
}

// liveHolder is the holder of role as the role lookup and the role-claim fixture name it: the
// first seeded session the listener's list holds that lists the role.
func (f *Fake) liveHolder(role string) (SessionSeed, bool) {
	for _, seed := range f.state.sessions {
		if f.state.live[seed.SessionID] && slices.Contains(seed.Roles, role) {
			return seed, true
		}
	}
	return SessionSeed{}, false
}

// successors answers GET /v1/sessions/<session_id>/successors: the fake models no handover
// record, so no session replaced sessionID, and the answer names none and no principal, as the
// real listener answers a session no record names.
func successors(sessionID string) reply {
	return reply{status: http.StatusOK, body: listenerwire.SessionSuccessors{SessionID: sessionID, Successors: []string{}}}
}

// readRegistry answers GET /v1/registry/<session_id>, the real listener's per-session read, which
// reads the session store through rather than the list behind GET /v1/sessions: a record that
// does not answer is the bus's 503 with Retry-After: 1; a session the store holds no entry for -
// never seeded, one whose record is absent, or one known only by its record read without stopped
// in the include selector - is 404 no live session (noLiveSession); a session known only by its
// record read with stopped is 200 listenerwire.StoppedSessionInfo; an unresponsive one read
// without unresponsive is 404 naming its state and heartbeat; and any other is its row
// (sessionInfo). A hit adds the session back to the listener's list, as the real read warms the
// list's cache.
func (f *Fake) readRegistry(r request, sessionID string) reply {
	if f.state.records[sessionID] == recordUnreadable {
		return reply{status: http.StatusServiceUnavailable, body: listenerwire.APIError{Error: busUnanswered}, retryAfter: "1"}
	}
	seed, ok := f.seeded(sessionID)
	stopped := f.state.stopped[sessionID]
	if !ok || f.state.records[sessionID] == recordAbsent || (stopped && !includes(r, includeStopped)) {
		return reply{status: http.StatusNotFound, body: noLiveSession(sessionID, seed, ok)}
	}
	if stopped {
		return reply{status: http.StatusOK, body: listenerwire.StoppedSessionInfo{
			SessionID:    sessionID,
			State:        sessionStopped,
			LastSeen:     cmp.Or(seed.LastSeen, stoppedLastSeen),
			Title:        seed.Title,
			Capabilities: orEmpty(seed.Capabilities),
			Topics:       topicsOf(seed),
		}}
	}
	info := f.sessionInfo(seed, f.now().UnixMilli())
	if info.State != session.Live && !includes(r, includeUnresponsive) {
		return reply{status: http.StatusNotFound, body: listenerwire.NoLiveSessionRefusal{
			Error:    contracts.NoLiveSession + " " + sessionID,
			State:    info.State,
			LastSeen: info.LastSeen,
		}}
	}
	f.state.live[sessionID] = true
	return reply{status: http.StatusOK, body: info}
}

// noLiveSession is the 404 of a read or a send for a session the listener holds no entry for, as
// the real listener writes it (cmd/listener's noLiveSession): state gone, and the "no live session
// <id>" prefix Dispatch classifies a delivery failure on, exactly. For a session the fake holds a
// seed of, which the listener saw register, it names the heartbeat it remembers (the seed's
// last_seen, else stoppedLastSeen); for an id never seeded it names none, and its error says so
// after the prefix.
func noLiveSession(sessionID string, seed SessionSeed, seeded bool) listenerwire.NoLiveSessionRefusal {
	if seeded {
		return listenerwire.NoLiveSessionRefusal{Error: contracts.NoLiveSession + " " + sessionID, State: session.Gone, LastSeen: cmp.Or(seed.LastSeen, stoppedLastSeen)}
	}
	return listenerwire.NoLiveSessionRefusal{
		Error: contracts.NoLiveSession + " " + sessionID + "; this listener does not know when it last registered",
		State: session.Gone,
	}
}

// issueAgents answers GET /v1/legion/agents?issue=<KEY>: 400 naming the issue as expected when the
// read names none, the registry's refusal while it is not ok, and otherwise every seeded entry of
// the issue (legionAnswer).
func (f *Fake) issueAgents(r request) reply {
	issue := r.URL.Query().Get("issue")
	if issue == "" {
		return reply{status: http.StatusBadRequest, body: listenerwire.APIError{Error: "issue is required", Expected: []string{"issue"}}}
	}
	if refused, ok := f.registryRefusal(); ok {
		return refused
	}
	return reply{status: http.StatusOK, body: listenerwire.LegionAgentList{Entries: f.legionAnswer(func(agent LegionAgent) bool { return agent.Issue == issue })}}
}

// roleAgents answers GET /v1/legion/agents/roles/<role_token>: the registry's refusal while it is
// not ok, and otherwise every seeded entry of the role token (legionAgent), newest first, with
// answering false, the flag of a project that stated none.
func (f *Fake) roleAgents(token string) reply {
	if refused, ok := f.registryRefusal(); ok {
		return refused
	}
	return reply{status: http.StatusOK, body: listenerwire.LegionRoleAgentList{
		LegionAgentList: listenerwire.LegionAgentList{Entries: f.legionAnswer(func(agent LegionAgent) bool { return agent.RoleToken == token })},
	}}
}

// agent answers GET /v1/legion/agents/sessions/<session_id>: the registry's refusal while it is
// not ok, 404 for a session the registry holds no entry of, and otherwise the session's entry
// (legionAnswer).
func (f *Fake) agent(sessionID string) reply {
	if refused, ok := f.registryRefusal(); ok {
		return refused
	}
	entries := f.legionAnswer(func(agent LegionAgent) bool { return agent.SessionID == sessionID })
	if len(entries) == 0 {
		return reply{status: http.StatusNotFound, body: listenerwire.APIError{Error: "unknown legion agent " + sessionID}}
	}
	return reply{status: http.StatusOK, body: entries[0]}
}

// registryRefusal is the three registry reads' answer while LegionRegistry names a state but ok:
// unopened, the listener whose bucket never opened (503, no Retry-After), and unreadable, a read
// the open bucket did not answer (503, Retry-After: 1).
func (f *Fake) registryRefusal() (reply, bool) {
	switch f.state.legionRegistry {
	case registryUnopened:
		return reply{status: http.StatusServiceUnavailable, body: listenerwire.APIError{Error: legionRegistryUnopened}}, true
	case registryUnreadable:
		return reply{status: http.StatusServiceUnavailable, body: listenerwire.APIError{Error: legionRegistryUnanswered}, retryAfter: "1"}, true
	}
	return reply{}, false
}

// legionAnswer is the registry read of the seeded entries chosen selects, as the real listener
// derives each at the read (listenerwire.LegionAgentAnswer): live from the session's own
// registration state (registrationIsLive), recorded_at the seed's, else its started_at, and,
// within its role token ordered by start, the session that replaced it and when, nil for the
// newest. Newest first within a role token; across tokens by role in workflow order
// (legionclaim.Roles), every other role after them, then by token. Succession is derived over every
// entry of each chosen token and the selection applied after, so the three reads never answer one
// session two ways.
func (f *Fake) legionAnswer(chosen func(LegionAgent) bool) []listenerwire.LegionAgentAnswer {
	tokens := map[string][]LegionAgent{}
	for _, agent := range f.state.legionAgents {
		if chosen(agent) {
			tokens[agent.RoleToken] = nil
		}
	}
	for _, agent := range f.state.legionAgents {
		if _, listed := tokens[agent.RoleToken]; listed {
			tokens[agent.RoleToken] = append(tokens[agent.RoleToken], agent)
		}
	}
	order := slices.SortedFunc(maps.Keys(tokens), func(a, b string) int {
		return cmp.Or(cmp.Compare(roleRank(tokens[a][0].Role), roleRank(tokens[b][0].Role)), cmp.Compare(a, b))
	})
	answers := []listenerwire.LegionAgentAnswer{}
	for _, token := range order {
		agents := slices.Clone(tokens[token])
		slices.SortStableFunc(agents, oldestFirst)
		var ofToken []listenerwire.LegionAgentAnswer
		for i, agent := range agents {
			if !chosen(agent) {
				continue
			}
			agent.RecordedAt = cmp.Or(agent.RecordedAt, agent.StartedAt)
			answer := listenerwire.LegionAgentAnswer{
				LegionAgent: listenerwire.LegionAgent{LegionAgentEntry: agent},
				Live:        f.registrationIsLive(agent.SessionID),
			}
			if i+1 < len(agents) {
				next := agents[i+1]
				answer.ReplacedBy, answer.ReplacedAt = &next.SessionID, &next.StartedAt
			}
			ofToken = append(ofToken, answer)
		}
		slices.Reverse(ofToken)
		answers = append(answers, ofToken...)
	}
	return answers
}

// roleRank is a role's place in the workflow order, every role outside it after them.
func roleRank(role string) int {
	if i := slices.Index(legionclaim.Roles, role); i >= 0 {
		return i
	}
	return len(legionclaim.Roles)
}

// oldestFirst orders one role token's sessions by when they started, then by when they were
// recorded, then by id, as the real registry orders them.
func oldestFirst(a, b LegionAgent) int {
	startedA, _ := time.Parse(time.RFC3339, a.StartedAt)
	startedB, _ := time.Parse(time.RFC3339, b.StartedAt)
	return cmp.Or(startedA.Compare(startedB),
		cmp.Compare(cmp.Or(a.RecordedAt, a.StartedAt), cmp.Or(b.RecordedAt, b.StartedAt)),
		cmp.Compare(a.SessionID, b.SessionID))
}

// registrationIsLive is what a registry read answers as live: the session's own registration
// state, never its place in the listener's list. A session whose record is absent, one known only
// by its record, and one never seeded hold no registration, so none of them is live.
func (f *Fake) registrationIsLive(sessionID string) bool {
	if f.state.records[sessionID] == recordAbsent || f.state.stopped[sessionID] {
		return false
	}
	_, ok := f.seeded(sessionID)
	return ok && f.stateOf(sessionID) == session.Live
}

// listInterests answers GET /v1/interests/: the list refusal while Lists names one, and otherwise
// every seeded interest row, or, for a read naming ?subject=, each row one of whose topics takes
// that subject in either of its name forms (contracts.TopicForms), as the real listener's
// store.Registry.ListMatching selects them, sorted by session.
func (f *Fake) listInterests(r request) reply {
	if refused, ok := f.listRefusal(); ok {
		return refused
	}
	subject := r.URL.Query().Get("subject")
	rows := []listenerwire.InterestRow{}
	for _, interest := range f.state.interests {
		if subject == "" || slices.ContainsFunc(contracts.TopicForms(subject), func(form string) bool {
			return slices.ContainsFunc(interest.Topics, func(topic string) bool { return topicTakes(topic, form) })
		}) {
			rows = append(rows, interest.row())
		}
	}
	slices.SortStableFunc(rows, func(a, b listenerwire.InterestRow) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return reply{status: http.StatusOK, body: rows}
}

// topicTakes reports whether the topic a session follows takes subject: each token the same, a *
// taking any one token and a final > every token left, one at least.
func topicTakes(topic, subject string) bool {
	tokens, subjectTokens := strings.Split(topic, "."), strings.Split(subject, ".")
	for i, token := range tokens {
		if token == ">" {
			return len(subjectTokens) > i
		}
		if i >= len(subjectTokens) || (token != "*" && token != subjectTokens[i]) {
			return false
		}
	}
	return len(tokens) == len(subjectTokens)
}

// readInterest answers GET /v1/interests/<session_id>: the seeded row, or the real listener's 404
// for a session its interest bucket holds no key for.
func (f *Fake) readInterest(sessionID string) reply {
	for _, interest := range f.state.interests {
		if interest.SessionID == sessionID {
			return reply{status: http.StatusOK, body: interest.row()}
		}
	}
	return reply{status: http.StatusNotFound, body: listenerwire.APIError{Error: "nats: key not found"}}
}

// unsubscribe answers POST /v1/interests/unsubscribe: the call is recorded as sent (GET
// /__fixture/unsubscribe-calls), the topics it names are taken off the session's seeded row, and
// it answers what the real listener answers, the topics the request named that the row no longer
// holds, each once, which is every one of them, or the empty list where the fake holds no row of
// the session.
func (f *Fake) unsubscribe(r request) reply {
	var body listenerwire.UnsubscribeRequest
	readProductBody(r, &body)
	f.state.unsubscribeCalls = append(f.state.unsubscribeCalls, body)
	removed := []string{}
	for i, interest := range f.state.interests {
		if interest.SessionID != body.SessionID {
			continue
		}
		f.state.interests[i].Topics = slices.DeleteFunc(slices.Clone(interest.Topics), func(topic string) bool { return slices.Contains(body.Topics, topic) })
		for _, topic := range body.Topics {
			if !slices.Contains(removed, topic) {
				removed = append(removed, topic)
			}
		}
		break
	}
	return reply{status: http.StatusOK, body: listenerwire.UnsubscribeResponse{Removed: removed}}
}

// send answers POST /v1/messages/send. The send is recorded first (GET /__fixture/sends), and, for
// a target whose sends a test holds (SessionPatch.SendHold), held open until a release of the
// hold, a reset, a reseed, Close, or its caller going away, which answers nothing and reports
// false; it is then answered on the state it finds (answerSend).
func (f *Fake) send(r request) (written, bool) {
	var message listenerwire.SendRequest
	readProductBody(r, &message)
	f.mu.Lock()
	sent := &SentMessage{SendRequest: message}
	f.state.sent = append(f.state.sent, sent)
	var held *hold
	if f.state.sendHolds[message.TargetSession] && !f.closed {
		held = &hold{session: message.TargetSession, sent: sent, released: make(chan struct{})}
		sent.Held = true
		f.state.holds = append(f.state.holds, held)
	}
	f.mu.Unlock()
	if held != nil {
		select {
		case <-held.released:
		case <-r.Context().Done():
			f.mu.Lock()
			f.releaseHolds(func(other *hold) bool { return other == held })
			f.mu.Unlock()
			return written{}, false
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.answerSend(r, message).encode(), true
}

// answerSend is a send's answer, as the real listener's send route answers each target: 503
// "service starting" for a target a test put behind the starting gate (send_status 503); 404 no
// live session (noLiveSession) for one never seeded, one a test answers so (send_status 404), and
// one neither the listener's list nor a known-session record holds; 409 for a stopped target of a
// send asking for a connected one (connected_only); and otherwise 200 listenerwire.SendResponse
// with the envelope the route stores, its recipient's state, the connection its send found
// (stopped for a session known only by its record, else what a test said of its entry, else
// connected) and that recipient's last registration. A repeat of an idempotency key to one
// recipient is answered duplicate, with the envelope of its first send as the real listener
// answers a stored copy (heldAnswer). The caller holds f.mu.
func (f *Fake) answerSend(r request, message listenerwire.SendRequest) reply {
	target := message.TargetSession
	status := f.state.sendStatuses[target]
	if status == http.StatusServiceUnavailable {
		return refusal(http.StatusServiceUnavailable, "service starting")
	}
	seed, ok := f.seeded(target)
	known := f.state.stopped[target]
	if status == http.StatusNotFound || !ok || (!known && !f.isLive(target)) {
		return reply{status: http.StatusNotFound, body: noLiveSession(target, seed, ok)}
	}
	connection := f.sendConnection(target)
	if connection == sendStopped && message.ConnectedOnly {
		return refusal(http.StatusConflict, "the session is stopped")
	}
	expectsReply, err := listenerwire.ParseExpectsReply(message.ExpectsReply)
	if err != nil {
		expectsReply = listenerwire.ExpectsReplyUnset
	}
	item := contracts.AgentSendEnvelope(target, message.IdempotencyKey, contracts.Message{
		Source:        message.Source,
		SourceSession: message.SourceSession,
		Text:          message.Message,
		Payload:       message.Payload,
		InReplyTo:     valueOf(message.InReplyTo),
		Supersedes:    valueOf(message.Supersedes),
		Urgency:       valueOf(message.Urgency),
		ExpectsReply:  expectsReply,
		ExpiresAt:     message.ExpiresAt,
	})
	item.Sender = f.senderOf(message.SourceSession)
	key := message.IdempotencyKey + "@" + target
	first, duplicate := f.state.published[key]
	if duplicate {
		item = heldAnswer(r, first, item)
	} else {
		f.state.published[key] = item
	}
	recipientState := f.stateOf(target)
	lastSeen := seen(seed, f.now().UnixMilli())
	if known {
		recipientState, lastSeen = session.Gone, cmp.Or(seed.LastSeen, stoppedLastSeen)
	}
	return reply{status: http.StatusOK, body: listenerwire.SendResponse{
		Envelope:       item,
		ExpectsReply:   expectsReplyAnswer(message.ExpectsReply, item.ExpectsReply),
		Recipient:      target,
		RecipientState: recipientState,
		State:          connection,
		LastSeen:       lastSeen,
		Duplicate:      duplicate,
	}}
}

// sendConnection is what a send to sessionID answers of its connection: stopped for a session
// known only by its record, else what a test said of its entry, else connected.
func (f *Fake) sendConnection(sessionID string) string {
	if f.state.stopped[sessionID] {
		return sendStopped
	}
	return cmp.Or(f.state.sendStates[sessionID], sendConnected)
}

// senderOf is the sender a send names its source session as, as the real listener stamps it: the
// session, and its machine, directory, title and roles where it is a seeded one; none for a send
// that names no source session, which every send of Dispatch's is.
func (f *Fake) senderOf(sourceSession string) *listenerwire.EnvelopeSender {
	if sourceSession == "" {
		return nil
	}
	sender := &listenerwire.EnvelopeSender{SessionID: sourceSession}
	if seed, ok := f.seeded(sourceSession); ok {
		sender.Machine, sender.Cwd, sender.Title, sender.Roles = seed.MachineID, seed.Dir, seed.Title, seed.Roles
	}
	return sender
}

// heldAnswer is the envelope a repeat of a send is answered with, first being the envelope its
// first send stored, as the real listener answers a stored copy (stored_copy.go): the copy whole
// to its own sender, which names the same source session as the copy names; to a request that
// reads the key-taken answer (listenerwire.ReadsKeyTaken, which Dispatch's client names), the
// copy's event_id, topic, dedupe key, times and expects_reply alone; and to any other request the
// envelope built for it.
func heldAnswer(r request, first, asked contracts.Envelope) contracts.Envelope {
	switch {
	case first.SourceSession != "" && first.Source == asked.Source && first.SourceSession == asked.SourceSession:
		return first
	case readsKeyTaken(r):
		return contracts.Envelope{
			EventID:      first.EventID,
			Topic:        first.Topic,
			DedupeKey:    first.DedupeKey,
			IssuedAt:     first.IssuedAt,
			ExpiresAt:    first.ExpiresAt,
			KeptAt:       first.KeptAt,
			ExpectsReply: first.ExpectsReply,
		}
	}
	return asked
}

// readsKeyTaken is whether r names the key-taken answer among those it reads, in any of its
// listenerwire.ReadsHeader values, with any case and spacing.
func readsKeyTaken(r request) bool {
	for _, value := range r.Header.Values(listenerwire.ReadsHeader) {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), listenerwire.ReadsKeyTaken) {
				return true
			}
		}
	}
	return false
}

// expectsReplyAnswer is the expects_reply a send's answer writes for the envelope it answers, as
// the real listener writes it: the request's own bytes where they read as the envelope's value, so
// each sender reads back the dialect it spoke, the envelope's value written out where they do not,
// and nothing where the envelope asks for no reply.
func expectsReplyAnswer(requested json.RawMessage, answered listenerwire.ExpectsReply) json.RawMessage {
	if answered == listenerwire.ExpectsReplyUnset {
		return nil
	}
	if spoken, err := listenerwire.ParseExpectsReply(requested); err == nil && spoken == answered {
		return requested
	}
	written, err := json.Marshal(answered)
	if err != nil {
		return nil
	}
	return written
}

func valueOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// readProductBody reads a product route's JSON body into into for what it holds: the routes
// Dispatch calls take the members they read and ignore the rest, and a body that is not JSON
// leaves into as it was, as fake-envoy.ts refused none of them.
func readProductBody(r request, into any) {
	_ = json.Unmarshal(r.body, into)
}

// orEmpty is values, or an empty list for none, so every list the fake answers is a JSON array.
func orEmpty[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// unescape is a path segment with its percent-encoding read, as decodeURIComponent read it, or
// the segment as sent when it does not decode.
func unescape(segment string) string {
	if decoded, err := url.PathUnescape(segment); err == nil {
		return decoded
	}
	return segment
}
