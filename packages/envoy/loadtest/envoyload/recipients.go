package envoyload

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The kinds of recipient a stored message has, the keys of recipients_per_message_by_kind.
const (
	// RecipientSession: a session whose topics follow the message's subject, or whose own agent
	// subject it is.
	RecipientSession = "session"
	// RecipientRole: a role's holder handed a role-marked forward, or the kept copy of a role with
	// no holder, which the role's next holder is handed.
	RecipientRole = "role"
	// RecipientServiceDurable: a service's durable consumer on the stream whose filter takes the
	// message.
	RecipientServiceDurable = "service_durable"
)

var recipientKinds = [...]string{RecipientSession, RecipientRole, RecipientServiceDurable}

// SessionState is the state of a session's record as the harness knows it.
type SessionState string

const (
	// SessionLive: the session runs and its record is current.
	SessionLive SessionState = "live"
	// SessionStopped: the session stopped; its record receives while Retained says the listener
	// keeps it and ExpiredAt has not passed.
	SessionStopped SessionState = "stopped"
	// SessionExpired: the record's lifetime is over.
	SessionExpired SessionState = "expired"
)

// SessionRecord is one session's row as the harness keeps it. AskedAt is when the harness asked the
// listener for this state and Since when the listener had accepted it, both zero for the run's start.
// A topic that the row changes is one the session may follow or not between the two.
type SessionRecord struct {
	SessionID     string
	Topics        []string
	State         SessionState
	Retained      bool
	ExpiredAt     time.Time
	ValidRow      bool
	InvalidReason string
	AskedAt       time.Time
	Since         time.Time
}

type sessionRow struct {
	SessionRecord
	changing   []string
	unanswered bool
}

func (r sessionRow) sameState(other sessionRow) bool {
	return slices.Equal(r.Topics, other.Topics) && slices.Equal(r.changing, other.changing) && r.unanswered == other.unanswered &&
		r.State == other.State && r.Retained == other.Retained && r.ExpiredAt.Equal(other.ExpiredAt) &&
		r.ValidRow == other.ValidRow && r.InvalidReason == other.InvalidReason
}

// RoleRecord is one role as the harness keeps it: the session holding it, "" for none since the run's
// start, when that change was asked for and since when it held, both zero for the run's start, and
// whether a send to the role with no holder is kept for its next holder.
type RoleRecord struct {
	Role            string
	HolderSessionID string
	AskedAt         time.Time
	Since           time.Time
	KeptCopy        bool
}

// Recipient is one eligible recipient of a message: its kind and its id (a session id, kept:<role>
// for a message on a role's kept lane, or a durable's name). Unsure says that the message was stored
// while the listener was changing what the session follows, so that the session can rightly receive
// it or not.
type Recipient struct {
	Kind   string
	ID     string
	Unsure bool
}

const keptRecipientPrefix = "kept:"

const keptRoleSweepInterval = 5 * time.Minute

type obligation struct {
	session  string
	unsure   bool
	seq      uint64
	sender   string
	holds    []roleHold
	calls    []RoleClaim
	forwards []RoleFrameForward
	kept     bool
}

type roleHold struct {
	session string
	first   string
	lostBy  string
	ended   bool
	asked   time.Time
	since   time.Time
	from    time.Time
	carrier uint64
	awaits  string
}

func (o obligation) carried(hold roleHold, until time.Time) roleHold {
	for _, forward := range o.forwards {
		if forward.StreamSeq == o.seq || forward.SessionID != hold.session || forward.StoredAt.Before(hold.asked) || !until.IsZero() && !forward.StoredAt.Before(until) {
			continue
		}
		hold.carrier, hold.from, hold.awaits = forward.StreamSeq, hold.since, UndecidedForwardLate
		if forward.StoredAt.After(hold.since) {
			hold.from = forward.StoredAt
		}
	}
	return hold
}

func (o obligation) after(hold roleHold, call RoleClaim, missed func(hold roleHold, until time.Time) bool) roleHold {
	if hold.lostBy != "" || hold.ended || call.Change == ChangeHandBack && call.SessionID != hold.session {
		return hold
	}
	until := call.effective()
	hold = o.carried(hold, until)
	if hold.session != "" && missed(hold, until) {
		return roleHold{first: hold.first, lostBy: hold.session}
	}
	next := roleHold{first: hold.first, asked: call.AskedAt, since: until, from: until, awaits: UndecidedForwardLate}
	switch {
	case call.Change == ChangeHandBack:
	case call.SessionID == o.sender:
		next.ended = true
	default:
		next.session, next.first = call.SessionID, cmp.Or(hold.first, call.SessionID)
		if call.SessionID == hold.session {
			next.carrier = hold.carrier
		}
	}
	return next
}

// A call with no answer leaves two holds of each: the one that stood, and the one that the call makes.
func (o obligation) walk(missed func(hold roleHold, until time.Time) bool) []roleHold {
	holds := o.holds
	for _, call := range o.calls {
		next := make([]roleHold, 0, len(holds)+1)
		for _, hold := range holds {
			if call.AnsweredAt == nil && !slices.Contains(next, hold) {
				next = append(next, hold)
			}
			if after := o.after(hold, call, missed); !slices.Contains(next, after) {
				next = append(next, after)
			}
		}
		holds = next
	}
	last := make([]roleHold, len(holds))
	for i, hold := range holds {
		last[i] = o.carried(hold, time.Time{})
	}
	return last
}

// Exclusion is one candidate a message reached and that receives nothing, with the reason.
type Exclusion struct {
	Kind   string
	ID     string
	Reason string
}

const (
	exclusionSender         = "sender"
	exclusionInvalidRow     = "invalid_row"
	exclusionPrivateLane    = "private_lane"
	exclusionExpired        = "expired"
	exclusionUnknown        = "unknown"
	exclusionNotRetained    = "stopped_not_retained"
	exclusionNotRoleHolder  = "not_role_holder"
	exclusionNotKept        = "not_kept"
	exclusionEphemeral      = "ephemeral"
	exclusionSessionDurable = "session_consumer"
	exclusionPassedOver     = "passed_over_consumer"
	exclusionUnreadable     = "unreadable"
)

// EligibleResult is the eligible recipients of one stored message: the count of each kind (every
// kind present, 0 included), each recipient, and each candidate excluded with its reason.
type EligibleResult struct {
	ByKind           map[string]int
	Recipients       []Recipient
	Exclusions       []Exclusion
	ServiceConsumers []ServiceConsumerEligibility

	owed []obligation
}

// RecipientLedger is the harness's independent session, topic, role and durable state. Its methods
// are safe for concurrent use.
type RecipientLedger struct {
	mu               sync.Mutex
	sessions         map[string][]sessionRow
	exact            map[string]map[string]bool
	wildcard         map[string]map[string]bool
	claims           map[string][]*RoleClaim
	keepsCopies      map[string]bool
	everHeld         map[string]bool
	serviceConsumers []*ServiceConsumerLifetime
	serviceExact     map[string]map[*ServiceConsumerLifetime]bool
	serviceWildcard  map[string]map[*ServiceConsumerLifetime]bool
	absences         sessionAbsences
	followChanges    []FollowChange
	roleClaims       []*RoleClaim
	lastAsked        map[string]askedChange
}

// NewRecipientLedger returns an empty ledger.
func NewRecipientLedger() *RecipientLedger {
	return &RecipientLedger{
		sessions:        make(map[string][]sessionRow),
		exact:           make(map[string]map[string]bool),
		wildcard:        make(map[string]map[string]bool),
		claims:          make(map[string][]*RoleClaim),
		keepsCopies:     make(map[string]bool),
		everHeld:        make(map[string]bool),
		serviceExact:    make(map[string]map[*ServiceConsumerLifetime]bool),
		serviceWildcard: make(map[string]map[*ServiceConsumerLifetime]bool),
		absences:        make(sessionAbsences),
		lastAsked:       make(map[string]askedChange),
	}
}

// PutSession records r as the session's record from r.Since on. Its earlier records stay known: a
// message is owed by the record that held when the stream stored it.
func (l *RecipientLedger) PutSession(r SessionRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !r.AskedAt.IsZero() && r.AskedAt.Before(r.Since) {
		l.askTopics(r.SessionID, r.Topics, r.AskedAt)
	}
	r.Topics = slices.Clone(r.Topics)
	l.putRow(sessionRow{SessionRecord: r})
}

func (l *RecipientLedger) putRow(r sessionRow) (changed bool) {
	rows := l.sessions[r.SessionID]
	if len(rows) > 0 {
		last := rows[len(rows)-1]
		if last.sameState(r) {
			return false
		}
		if r.Since.Before(last.Since) {
			r.Since = last.Since
		}
	}
	for _, topic := range slices.Concat(r.Topics, r.changing) {
		index := l.topicIndex(topic)
		if index[topic] == nil {
			index[topic] = map[string]bool{}
		}
		index[topic][r.SessionID] = true
	}
	l.sessions[r.SessionID] = append(rows, r)
	return true
}

func (l *RecipientLedger) lastRow(id string) sessionRow {
	if rows := l.sessions[id]; len(rows) > 0 {
		return rows[len(rows)-1]
	}
	return sessionRow{SessionRecord: SessionRecord{SessionID: id, State: SessionLive, ValidRow: true}, unanswered: true}
}

func (r *sessionRow) unsettle(topics []string) {
	r.changing = slices.Clone(r.changing)
	for _, topic := range topics {
		if !slices.Contains(r.changing, topic) {
			r.changing = append(r.changing, topic)
		}
	}
}

func topicsWithout(topics, removed []string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return slices.Contains(removed, topic) })
}

func (l *RecipientLedger) askTopics(id string, topics []string, at time.Time) (changed bool) {
	row := l.lastRow(id)
	dropped := topicsWithout(row.Topics, topics)
	row.unsettle(slices.Concat(dropped, topicsWithout(topics, row.Topics)))
	row.Topics, row.Since = topicsWithout(row.Topics, dropped), at
	return l.putRow(row)
}

func (l *RecipientLedger) askFollow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked(FollowChange{SessionID: id, Change: ChangeFollow, Topics: nonNilSlice(slices.Clone(topics)), AskedAt: at}, l.askTopics(id, topics, at))
}

func (l *RecipientLedger) follow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answered(id, at, l.putRow(sessionRow{SessionRecord: SessionRecord{SessionID: id, Topics: slices.Clone(topics), State: SessionLive, ValidRow: true, Since: at}}))
}

func (l *RecipientLedger) askUnfollow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.lastRow(id)
	kept := topicsWithout(row.Topics, topics)
	row.unsettle(topicsWithout(row.Topics, kept))
	row.Topics, row.Since = kept, at
	l.asked(FollowChange{SessionID: id, Change: ChangeUnfollow, Topics: nonNilSlice(slices.Clone(topics)), AskedAt: at}, l.putRow(row))
}

func (l *RecipientLedger) unfollow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.lastRow(id)
	row.Topics, row.changing, row.Since = topicsWithout(row.Topics, topics), topicsWithout(row.changing, topics), at
	l.answered(id, at, l.putRow(row))
}

func (l *RecipientLedger) stop(id string, asked, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.lastRow(id)
	row.State, row.Retained, row.Since = SessionStopped, true, at
	l.asked(FollowChange{SessionID: id, Change: ChangeStop, Topics: []string{}, AskedAt: asked}, false)
	l.answered(id, at, l.putRow(row))
}

func (l *RecipientLedger) reads(id string, reads bool, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, gone := l.absences.leftAt(id)
	switch all := l.absences[id]; {
	case reads && gone:
		all[len(all)-1].until = at
	case !reads && !gone:
		l.absences[id] = append(all, absence{from: at})
	}
}

func (l *RecipientLedger) awaySessions() sessionAbsences {
	l.mu.Lock()
	defer l.mu.Unlock()
	away := make(sessionAbsences, len(l.absences))
	for id, all := range l.absences {
		away[id] = slices.Clone(all)
	}
	return away
}

func (l *RecipientLedger) rowAt(id string, at time.Time) (row sessionRow, found bool) {
	for _, r := range l.sessions[id] {
		if r.Since.After(at) {
			break
		}
		row, found = r, true
	}
	return row, found
}

func (l *RecipientLedger) reach(msg StoredMessage, id string, own bool, result *EligibleResult) {
	row, found := l.rowAt(id, msg.StoredAt)
	if !found {
		return
	}
	covers := func(topic string) bool { return subjectMatches(topic, msg.Subject) }
	sure := own && !row.unanswered || slices.ContainsFunc(row.Topics, covers)
	if !sure && !own && !slices.ContainsFunc(row.changing, covers) {
		return
	}
	if why := rowExclusion(row.SessionRecord, msg.StoredAt); why != "" {
		result.exclude(RecipientSession, id, why)
		return
	}
	result.ByKind[RecipientSession]++
	result.Recipients = append(result.Recipients, Recipient{Kind: RecipientSession, ID: id, Unsure: !sure})
	result.owed = append(result.owed, obligation{session: id, unsure: !sure, seq: msg.StreamSeq, holds: []roleHold{{session: id, first: id, from: msg.StoredAt, carrier: msg.StreamSeq}}})
}

func (l *RecipientLedger) topicIndex(topic string) map[string]map[string]bool {
	for token := range strings.SplitSeq(topic, ".") {
		if token == "*" || token == ">" {
			return l.wildcard
		}
	}
	return l.exact
}

// PutRole records r as the role's record from r.Since on. The role's earlier holders stay known: a
// message is owed to the holder of when the stream stored it, and passes on with the role.
func (l *RecipientLedger) PutRole(r RoleRecord) {
	if r.AskedAt.IsZero() {
		r.AskedAt = r.Since
	}
	if r.HolderSessionID != "" {
		l.roleAnswered(l.askRole(r.Role, ChangeClaim, r.HolderSessionID, r.AskedAt), r.Since)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepsCopies[r.Role] = r.KeptCopy
}

func (l *RecipientLedger) askRole(role, change, session string, at time.Time) *RoleClaim {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	call := &RoleClaim{Role: role, Change: change, SessionID: session, AskedAt: wallTime(at)}
	if change == ChangeClaim {
		l.everHeld[session] = true
	}
	l.keepsCopies[role] = true
	l.roleClaims = append(l.roleClaims, call)
	l.claims[role] = append(l.claims[role], call)
	l.orderClaims(role)
	return call
}

func (l *RecipientLedger) roleAnswered(call *RoleClaim, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	call.AnsweredAt = new(wallTime(at))
	l.orderClaims(call.Role)
}

func (l *RecipientLedger) orderClaims(role string) {
	slices.SortStableFunc(l.claims[role], func(a, b *RoleClaim) int { return a.effective().Compare(b.effective()) })
}

func (l *RecipientLedger) holdersAt(role, on string, at time.Time) (holders []string, later []RoleClaim) {
	type state struct {
		session string
		held    bool
	}
	states := []state{{}}
	calls := l.claims[role]
	for len(calls) > 0 && !calls[0].effective().After(at) {
		call := calls[0]
		calls = calls[1:]
		var next []state
		for _, before := range states {
			after := before
			switch {
			case call.Change == ChangeClaim:
				after = state{call.SessionID, before.held || call.SessionID == on}
			case before.session == call.SessionID:
				after.session = ""
			}
			if call.AnsweredAt == nil && !slices.Contains(next, before) {
				next = append(next, before)
			}
			if !slices.Contains(next, after) {
				next = append(next, after)
			}
		}
		states = next
	}
	for _, call := range calls {
		if on != "" && call.Change == ChangeClaim && call.SessionID == on && !call.AskedAt.After(at) {
			states = []state{{on, true}}
		}
		later = append(later, *call)
	}
	if slices.ContainsFunc(states, func(s state) bool { return s.held }) {
		states = slices.DeleteFunc(states, func(s state) bool { return !s.held })
	}
	for _, s := range states {
		if !slices.Contains(holders, s.session) {
			holders = append(holders, s.session)
		}
	}
	return holders, later
}

func (l *RecipientLedger) mayHold(role, session string, at time.Time) bool {
	holders, later := l.holdersAt(role, "", at)
	return slices.Contains(holders, session) || slices.ContainsFunc(later, func(call RoleClaim) bool {
		return call.Change == ChangeClaim && call.SessionID == session && !call.AskedAt.After(at)
	})
}

func (l *RecipientLedger) roleObligation(msg StoredMessage, role, on string) obligation {
	holders, later := l.holdersAt(role, on, msg.StoredAt)
	owed := obligation{seq: msg.StreamSeq, sender: msg.SenderSession, kept: on == ""}
	for _, session := range holders {
		hold := roleHold{session: session, first: session, since: msg.StoredAt, from: msg.StoredAt}
		switch {
		case on == "":
			hold.from, hold.awaits = msg.StoredAt.Add(keptRoleSweepInterval), UndecidedSweepDue
		case session == on:
			hold.carrier = msg.StreamSeq
		default:
			hold.awaits = UndecidedForwardLate
		}
		if session != "" && session == msg.SenderSession {
			hold = roleHold{ended: true}
		}
		owed.holds = append(owed.holds, hold)
	}
	for _, call := range later {
		if !msg.KeepUntil.IsZero() && !call.AskedAt.Before(msg.KeepUntil) {
			break
		}
		owed.calls = append(owed.calls, call)
	}
	reached := false
	reaches := func(hold roleHold, _ time.Time) bool {
		reached = reached || hold.session != "" && hold.session == on
		return false
	}
	for _, hold := range owed.walk(reaches) {
		reaches(hold, time.Time{})
		owed.session = cmp.Or(owed.session, hold.first)
	}
	if reached && on != owed.session {
		owed.forwards = append(owed.forwards, RoleFrameForward{SessionID: on, StreamSeq: msg.StreamSeq, StoredAt: msg.StoredAt})
	}
	for _, forward := range msg.forwards() {
		if l.mayHold(role, forward.SessionID, forward.StoredAt) {
			owed.forwards = append(owed.forwards, forward)
		}
	}
	return owed
}

// EligibleRecipients returns msg's session and role recipients, by what the ledger held when the
// stream stored msg. A session whose record changed at that moment is a recipient that is Unsure.
// Service recipients require consumer observations and a phase window; use EligibleRecipientsInWindow.
//
// A role message (RecipientKind RecipientRole) is a role recipient alone, whoever's agent subject
// carries it: the session that held the role when the message was stored, or the one whose subject
// carries it where that one was claiming the role. A session whose claim got no answer may hold the
// role, and does where a message for the role is on its subject. With no holder it is the next
// session that took the role before the message's keep time ended. A role's kept lane reaches its next holder when the
// role keeps copies and a listener can read the message (StoredMessage.Unreadable). A role forward to
// its sender is excluded.
// Every other message reaches each session whose topics match its subject by NATS wildcards, or
// whose own subject it is, an agent subject or one of the per-session forms
// (contracts.PerSessionFormOf), except on the listener's own lanes (kept, resume, takeover), which
// no session follows. A reached session receives when its row is valid and within its lifetime, even
// when it sent the message.
func (l *RecipientLedger) EligibleRecipients(msg StoredMessage) EligibleResult {
	return l.eligibleRecipients(msg, time.Time{}, time.Time{}, false)
}

func (l *RecipientLedger) eligibleRecipients(msg StoredMessage, from, until time.Time, observed bool) EligibleResult {
	result := EligibleResult{ByKind: make(map[string]int, len(recipientKinds))}
	for _, kind := range recipientKinds {
		result.ByKind[kind] = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if msg.RecipientKind == RecipientRole {
		l.roleRecipient(msg, &result)
	} else {
		l.sessionRecipients(msg, &result)
	}
	if observed {
		l.observedServiceRecipients(msg, from, until, &result)
	}
	return result
}

func (l *RecipientLedger) sessionRecipients(msg StoredMessage, result *EligibleResult) {
	reason := ""
	switch eventline.SubjectFamily(msg.Subject) {
	case "envoy_kept", "envoy_resume", "envoy_takeover":
		reason = exclusionPrivateLane
	}
	reached := map[string]bool{}
	own, direct := agentSubjectSession(msg.Subject)
	if direct {
		reached[own] = true
	}
	if subjectMatches(msg.Subject, msg.Subject) {
		maps.Copy(reached, l.exact[msg.Subject])
	}
	for topic, sessions := range l.wildcard {
		if subjectMatches(topic, msg.Subject) {
			maps.Copy(reached, sessions)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(reached)) {
		if reason != "" {
			result.exclude(RecipientSession, id, reason)
			continue
		}
		l.reach(msg, id, direct && own == id, result)
	}
}

func (l *RecipientLedger) roleRecipient(msg StoredMessage, result *EligibleResult) {
	if role, _, kept := bus.ParseKeptRoleSubject(msg.Subject); kept {
		if !l.keepsCopies[role] {
			result.exclude(RecipientRole, role, exclusionNotKept)
			return
		}
		if msg.Unreadable {
			result.exclude(RecipientRole, role, exclusionUnreadable)
			return
		}
		result.add(RecipientRole, keptRecipientPrefix+role)
		if owed := l.roleObligation(msg, role, ""); msg.CopyOf == 0 && owed.session != "" {
			result.owed = append(result.owed, owed)
		}
		return
	}
	on, direct := agentSubjectSession(msg.Subject)
	if !direct {
		result.exclude(RecipientRole, msg.Subject, exclusionPrivateLane)
		return
	}
	owed, holder := obligation{session: on, seq: msg.StreamSeq, holds: []roleHold{{session: on, first: on, from: msg.StoredAt, carrier: msg.StreamSeq}}}, on
	switch {
	case msg.Role != "":
		owed = l.roleObligation(msg, msg.Role, on)
		holder = owed.session
		if l.mayHold(msg.Role, msg.SenderSession, msg.StoredAt) && holder == "" {
			holder = msg.SenderSession
		}
	case !l.everHeld[on]:
		holder = ""
	}
	switch {
	case holder == "" && msg.Role != "":
		result.exclude(RecipientRole, msg.Role, exclusionNotRoleHolder)
	case holder != "" && holder == msg.SenderSession:
		result.exclude(RecipientRole, holder, exclusionSender)
	case holder == "":
		result.exclude(RecipientRole, on, exclusionNotRoleHolder)
	case len(l.sessions[holder]) == 0:
		result.exclude(RecipientRole, holder, exclusionUnknown)
	default:
		if row, found := l.rowAt(holder, msg.StoredAt); found {
			if why := rowExclusion(row.SessionRecord, msg.StoredAt); why != "" {
				result.exclude(RecipientRole, holder, why)
				return
			}
		}
		result.add(RecipientRole, holder)
		result.owed = append(result.owed, owed)
	}
}

const passedOverConsumerNamePrefix = "p-"

func rowExclusion(r SessionRecord, storedAt time.Time) string {
	if !r.ValidRow {
		if r.InvalidReason != "" {
			return r.InvalidReason
		}
		return exclusionInvalidRow
	}
	switch r.State {
	case SessionLive:
	case SessionStopped:
		if !r.Retained {
			return exclusionNotRetained
		}
	case SessionExpired:
		return exclusionExpired
	default:
		return exclusionUnknown
	}
	if !r.ExpiredAt.IsZero() && !storedAt.Before(r.ExpiredAt) {
		return exclusionExpired
	}
	return ""
}

func (r *EligibleResult) add(kind, id string) {
	r.ByKind[kind]++
	r.Recipients = append(r.Recipients, Recipient{Kind: kind, ID: id})
}

func (r *EligibleResult) exclude(kind, id, reason string) {
	r.Exclusions = append(r.Exclusions, Exclusion{kind, id, reason})
}

func agentSubjectSession(subject string) (string, bool) {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session, true
	}
	rest, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !ok || rest == "" {
		return "", false
	}
	project, session, scoped := strings.Cut(rest, ".")
	if !scoped {
		return project, !strings.ContainsAny(project, "*>")
	}
	if project == "" || strings.ContainsAny(project, "*>") || session == "" || strings.ContainsAny(session, ".*>") {
		return "", false
	}
	return session, true
}

func subjectMatches(pattern, subject string) bool {
	for {
		p, pRest, pMore := strings.Cut(pattern, ".")
		if p == ">" {
			return !pMore && subject != ""
		}
		s, sRest, sMore := strings.Cut(subject, ".")
		if s == "" || (p != "*" && p != s) {
			return false
		}
		if !pMore || !sMore {
			return pMore == sMore
		}
		pattern, subject = pRest, sRest
	}
}
