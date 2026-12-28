package envoyload

import (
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
	// SessionUnknown: a session the harness holds no record of.
	SessionUnknown SessionState = "unknown"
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

// RoleRecord is one role as the harness keeps it: the session holding it, "" for none, when that
// change was asked for and since when it held, both zero for the run's start, and whether a send to
// the role with no holder is kept for its next holder.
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

// keptRoleSweepInterval is how often the listener walks the kept lanes of roles that no session
// claims anew (roleWakeInterval, cmd/listener/wake.go).
const keptRoleSweepInterval = 5 * time.Minute

type obligation struct {
	session  string
	unsure   bool
	holds    []roleHold
	forwards []RoleFrameForward
	kept     bool
}

type roleHold struct {
	session string
	asked   time.Time
	since   time.Time
	from    time.Time
	until   time.Time
	carrier uint64
	awaits  string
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
	claims           map[string][]RoleRecord
	everHeld         map[string]bool
	serviceConsumers []*ServiceConsumerLifetime
	serviceExact     map[string]map[*ServiceConsumerLifetime]bool
	serviceWildcard  map[string]map[*ServiceConsumerLifetime]bool
	excluded         []subjectExclusion
}

type subjectExclusion struct {
	pattern, reason string
}

// NewRecipientLedger returns an empty ledger.
func NewRecipientLedger() *RecipientLedger {
	return &RecipientLedger{
		sessions:        make(map[string][]sessionRow),
		exact:           make(map[string]map[string]bool),
		wildcard:        make(map[string]map[string]bool),
		claims:          make(map[string][]RoleRecord),
		everHeld:        make(map[string]bool),
		serviceExact:    make(map[string]map[*ServiceConsumerLifetime]bool),
		serviceWildcard: make(map[string]map[*ServiceConsumerLifetime]bool),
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

func (l *RecipientLedger) putRow(r sessionRow) {
	rows := l.sessions[r.SessionID]
	if len(rows) > 0 {
		last := rows[len(rows)-1]
		if last.sameState(r) {
			return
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

func (l *RecipientLedger) askTopics(id string, topics []string, at time.Time) {
	row := l.lastRow(id)
	dropped := topicsWithout(row.Topics, topics)
	row.unsettle(slices.Concat(dropped, topicsWithout(topics, row.Topics)))
	row.Topics, row.Since = topicsWithout(row.Topics, dropped), at
	l.putRow(row)
}

// askFollow records that the listener is asked at at to have session id follow topics and nothing
// else. A topic that this changes is one the session may follow or not until follow records the
// listener's yes: a call that is refused or gets no answer can have been carried out in part.
func (l *RecipientLedger) askFollow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.askTopics(id, topics, at)
}

func (l *RecipientLedger) follow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.PutSession(SessionRecord{SessionID: id, Topics: topics, State: SessionLive, ValidRow: true, Since: at})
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
	l.putRow(row)
}

func (l *RecipientLedger) unfollow(id string, topics []string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.lastRow(id)
	row.Topics, row.changing, row.Since = topicsWithout(row.Topics, topics), topicsWithout(row.changing, topics), at
	l.putRow(row)
}

func (l *RecipientLedger) stop(id string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.lastRow(id)
	row.State, row.Retained, row.Since = SessionStopped, true, at
	l.putRow(row)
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
	result.owed = append(result.owed, obligation{session: id, unsure: !sure, holds: []roleHold{{session: id, from: msg.StoredAt, carrier: msg.StreamSeq}}})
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
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.AskedAt.IsZero() {
		r.AskedAt = r.Since
	}
	if r.HolderSessionID != "" {
		l.everHeld[r.HolderSessionID] = true
	}
	claims := l.claims[r.Role]
	at := len(claims)
	for at > 0 && claims[at-1].Since.After(r.Since) {
		at--
	}
	l.claims[r.Role] = slices.Insert(claims, at, r)
}

func (l *RecipientLedger) mayHold(role, session string, at time.Time) bool {
	holds := false
	for _, claim := range l.claims[role] {
		switch {
		case !claim.Since.After(at):
			holds = claim.HolderSessionID == session
		case !claim.AskedAt.After(at) && claim.HolderSessionID == session:
			return true
		}
	}
	return holds
}

// roleObligation follows a role message from the session that held the role when the stream stored
// it to each one that takes the role while the listener keeps the message. on is the session whose
// own subject carries it, "" for a message on the role's kept lane. A session that is claiming the
// role holds it already for what its own subject carries, since the listener forwards before it
// answers the claim. A claim by the message's own sender ends it: the listener forwards none back.
func (l *RecipientLedger) roleObligation(msg StoredMessage, role, on string) obligation {
	claims := l.claims[role]
	next := 0
	for next < len(claims) && !claims[next].Since.After(msg.StoredAt) {
		next++
	}
	first := roleHold{since: msg.StoredAt, from: msg.StoredAt}
	if next > 0 {
		first.session = claims[next-1].HolderSessionID
	}
	if on != "" && l.mayHold(role, on, msg.StoredAt) {
		first.session = on
	}
	switch {
	case on == "":
		first.from, first.awaits = msg.StoredAt.Add(keptRoleSweepInterval), UndecidedSweepDue
	case first.session == on:
		first.carrier = msg.StreamSeq
	default:
		first.awaits = UndecidedForwardLate
	}
	owed := obligation{holds: []roleHold{first}, kept: on == ""}
	ended := first.session != "" && first.session == msg.SenderSession
	if ended {
		owed.holds[0].session = ""
	}
	for _, claim := range claims[next:] {
		if ended || !msg.KeepUntil.IsZero() && !claim.AskedAt.Before(msg.KeepUntil) {
			break
		}
		last := &owed.holds[len(owed.holds)-1]
		last.until = claim.Since
		hold := roleHold{session: claim.HolderSessionID, asked: claim.AskedAt, since: claim.Since, from: claim.Since, awaits: UndecidedForwardLate}
		if ended = hold.session != "" && hold.session == msg.SenderSession; ended {
			hold.session = ""
		}
		owed.holds = append(owed.holds, hold)
	}
	for _, hold := range owed.holds {
		if owed.session == "" {
			owed.session = hold.session
		}
		if hold.session != "" && hold.session == on && on != owed.session && len(owed.forwards) == 0 {
			owed.forwards = append(owed.forwards, RoleFrameForward{SessionID: on, StreamSeq: msg.StreamSeq, StoredAt: msg.StoredAt})
		}
	}
	for _, forward := range msg.forwards() {
		if !l.mayHold(role, forward.SessionID, forward.StoredAt) {
			continue
		}
		owed.forwards = append(owed.forwards, forward)
		for i := range owed.holds {
			hold := &owed.holds[i]
			if hold.session != forward.SessionID || forward.StoredAt.Before(hold.asked) || !hold.until.IsZero() && !forward.StoredAt.Before(hold.until) {
				continue
			}
			hold.carrier, hold.from, hold.awaits = forward.StreamSeq, hold.since, UndecidedForwardLate
			if forward.StoredAt.After(hold.since) {
				hold.from = forward.StoredAt
			}
		}
	}
	for i := 1; i < len(owed.holds); i++ {
		if hold, before := &owed.holds[i], owed.holds[i-1]; hold.carrier == 0 && hold.session == before.session {
			hold.carrier = before.carrier
		}
	}
	return owed
}

// ExcludeSubjects declares that no session receives a message whose subject pattern matches: a
// subject the build under test does not advertise, or one a case excludes. Each session that would
// follow such a message is recorded excluded under reason.
func (l *RecipientLedger) ExcludeSubjects(pattern, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.excluded = append(l.excluded, subjectExclusion{pattern, reason})
}

// EligibleRecipients returns msg's session and role recipients, by what the ledger held when the
// stream stored msg. A session whose record changed at that moment is a recipient that is Unsure.
// Service recipients require consumer observations and a phase window; use EligibleRecipientsInWindow.
//
// A role message (RecipientKind RecipientRole) is a role recipient alone, whoever's agent subject
// carries it: the session that held the role when the message was stored, or the one whose subject
// carries it where that one was claiming the role. With no holder it is the next session that took
// the role before the message's keep time ended. A role's kept lane reaches its next holder when the
// role keeps copies. A role forward to its sender is excluded.
// Every other message reaches each session whose topics match its subject by NATS wildcards, or
// whose own agent subject it is in either form, except on the listener's own lanes (kept, resume,
// takeover), which no session follows, and on a declared excluded subject. A reached session
// receives when its row is valid and within its lifetime, even when it sent the message.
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
	for _, x := range l.excluded {
		if reason == "" && subjectMatches(x.pattern, msg.Subject) {
			reason = x.reason
		}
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
		claims := l.claims[role]
		if len(claims) == 0 || !claims[len(claims)-1].KeptCopy {
			result.exclude(RecipientRole, role, exclusionNotKept)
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
	owed, holder := obligation{session: on, holds: []roleHold{{session: on, from: msg.StoredAt, carrier: msg.StreamSeq}}}, on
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
