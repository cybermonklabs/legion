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

func (r SessionRecord) sameState(other SessionRecord) bool {
	return slices.Equal(r.Topics, other.Topics) && r.State == other.State && r.Retained == other.Retained &&
		r.ExpiredAt.Equal(other.ExpiredAt) && r.ValidRow == other.ValidRow && r.InvalidReason == other.InvalidReason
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
// for a kept copy, or a durable's name). Unsure says that the message was stored while the listener
// was changing what the session follows, so that the session can rightly receive it or not.
type Recipient struct {
	Kind   string
	ID     string
	Unsure bool
}

const keptRecipientPrefix = "kept:"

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
}

// RecipientLedger is the harness's independent session, topic, role and durable state. Its methods
// are safe for concurrent use.
type RecipientLedger struct {
	mu               sync.Mutex
	sessions         map[string][]SessionRecord
	exact            map[string]map[string]bool
	wildcard         map[string]map[string]bool
	held             map[string]map[string]time.Time
	holders          map[string][]RoleRecord
	roles            map[string]RoleRecord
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
		sessions:        make(map[string][]SessionRecord),
		exact:           make(map[string]map[string]bool),
		wildcard:        make(map[string]map[string]bool),
		held:            make(map[string]map[string]time.Time),
		holders:         make(map[string][]RoleRecord),
		roles:           make(map[string]RoleRecord),
		serviceExact:    make(map[string]map[*ServiceConsumerLifetime]bool),
		serviceWildcard: make(map[string]map[*ServiceConsumerLifetime]bool),
	}
}

// PutSession records r as the session's record from r.Since on. Its earlier records stay known: a
// message is owed by the record that held when the stream stored it.
func (l *RecipientLedger) PutSession(r SessionRecord) {
	r.Topics = slices.Clone(r.Topics)
	if r.AskedAt.IsZero() {
		r.AskedAt = r.Since
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rows := l.sessions[r.SessionID]
	if len(rows) > 0 && rows[len(rows)-1].sameState(r) {
		return
	}
	for _, topic := range r.Topics {
		index := l.topicIndex(topic)
		if index[topic] == nil {
			index[topic] = map[string]bool{}
		}
		index[topic][r.SessionID] = true
	}
	l.sessions[r.SessionID] = append(rows, r)
}

func (l *RecipientLedger) rowsAt(id string, at time.Time) (rows []SessionRecord, settled bool) {
	all := l.sessions[id]
	first := 0
	for i, r := range all {
		if r.Since.After(at) {
			break
		}
		first, settled = i, true
	}
	for i := first; i < len(all) && (i == first && settled || !all[i].AskedAt.After(at)); i++ {
		rows = append(rows, all[i])
	}
	return rows, settled
}

func (l *RecipientLedger) reach(kind, id string, at time.Time, follows func(SessionRecord) bool, result *EligibleResult) {
	rows, settled := l.rowsAt(id, at)
	owed, why := 0, ""
	for _, r := range rows {
		if !follows(r) {
			continue
		}
		if reason := rowExclusion(r, at); reason != "" {
			why = reason
			continue
		}
		owed++
	}
	switch {
	case owed > 0:
		result.ByKind[kind]++
		result.Recipients = append(result.Recipients, Recipient{Kind: kind, ID: id, Unsure: !settled || owed < len(rows)})
	case why != "":
		result.exclude(kind, id, why)
	}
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
// message stored while one of them held the role is owed to it.
func (l *RecipientLedger) PutRole(r RoleRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.AskedAt.IsZero() {
		r.AskedAt = r.Since
	}
	if r.HolderSessionID != "" {
		if l.held[r.HolderSessionID] == nil {
			l.held[r.HolderSessionID] = make(map[string]time.Time)
		}
		if first, ok := l.held[r.HolderSessionID][r.Role]; !ok || r.AskedAt.Before(first) {
			l.held[r.HolderSessionID][r.Role] = r.AskedAt
		}
	}
	l.holders[r.Role] = append(l.holders[r.Role], r)
	l.roles[r.Role] = r
}

func (l *RecipientLedger) holderAt(role string, at time.Time) string {
	holder := ""
	for _, r := range l.holders[role] {
		if r.Since.After(at) {
			break
		}
		holder = r.HolderSessionID
	}
	return holder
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
// A role message (RecipientKind RecipientRole) is a role recipient alone. It is owed to the session
// whose agent subject carries it where that session had asked for the message's role by then, whoever
// held the role at that moment, since the listener can forward before it answers the claim. On
// another session's subject it is owed to the role's holder when it was stored. A role's kept lane
// reaches its next holder when the role keeps copies. A role forward to its sender is excluded.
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
	if direct && len(l.sessions[own]) > 0 {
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
		l.reach(RecipientSession, id, msg.StoredAt, func(r SessionRecord) bool {
			return direct && own == id || slices.ContainsFunc(r.Topics, func(topic string) bool { return subjectMatches(topic, msg.Subject) })
		}, result)
	}
}

func (l *RecipientLedger) roleRecipient(msg StoredMessage, result *EligibleResult) {
	if role, _, kept := bus.ParseKeptRoleSubject(msg.Subject); kept {
		if r, ok := l.roles[role]; ok && r.KeptCopy {
			result.add(RecipientRole, keptRecipientPrefix+role)
		} else {
			result.exclude(RecipientRole, role, exclusionNotKept)
		}
		return
	}
	holder, direct := agentSubjectSession(msg.Subject)
	claimed, held := l.held[holder][msg.Role]
	if direct && msg.Role != "" && (!held || claimed.After(msg.StoredAt)) {
		holder = l.holderAt(msg.Role, msg.StoredAt)
		if holder == "" {
			result.exclude(RecipientRole, msg.Role, exclusionNotRoleHolder)
			return
		}
	}
	switch {
	case !direct:
		result.exclude(RecipientRole, msg.Subject, exclusionPrivateLane)
	case holder == msg.SenderSession:
		result.exclude(RecipientRole, holder, exclusionSender)
	case msg.Role == "" && len(l.held[holder]) == 0:
		result.exclude(RecipientRole, holder, exclusionNotRoleHolder)
	case len(l.sessions[holder]) == 0:
		result.exclude(RecipientRole, holder, exclusionUnknown)
	default:
		l.reach(RecipientRole, holder, msg.StoredAt, func(SessionRecord) bool { return true }, result)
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
