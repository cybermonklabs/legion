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

// SessionRecord is one session's row as the harness keeps it.
type SessionRecord struct {
	SessionID     string
	Topics        []string
	State         SessionState
	Retained      bool
	ExpiredAt     time.Time
	ValidRow      bool
	InvalidReason string
}

// RoleRecord is one role as the harness keeps it: the session holding it, "" for none, and whether
// a send to it with no holder is kept for its next holder.
type RoleRecord struct {
	Role            string
	HolderSessionID string
	KeptCopy        bool
}

// ServiceDurableRecord is one durable consumer of the stream: its name, its filter subjects (none
// takes every subject) and whether it is active.
type ServiceDurableRecord struct {
	Name           string
	FilterSubjects []string
	Active         bool
}

// Recipient is one eligible recipient of a message: its kind and its id (a session id, kept:<role>
// for a kept copy, or a durable's name).
type Recipient struct {
	Kind string
	ID   string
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
	exclusionInactive       = "inactive"
	exclusionEphemeral      = "ephemeral"
	exclusionSessionDurable = "session_consumer"
	exclusionPassedOver     = "passed_over_consumer"
)

// EligibleResult is the eligible recipients of one stored message: the count of each kind (every
// kind present, 0 included), each recipient, and each candidate excluded with its reason.
type EligibleResult struct {
	ByKind     map[string]int
	Recipients []Recipient
	Exclusions []Exclusion
}

// RecipientLedger is the harness's independent session, topic, role and durable state. Its methods
// are safe for concurrent use.
type RecipientLedger struct {
	mu       sync.Mutex
	sessions map[string]SessionRecord
	roles    map[string]RoleRecord
	durables map[string]ServiceDurableRecord
	excluded []subjectExclusion
}

type subjectExclusion struct {
	pattern, reason string
}

// NewRecipientLedger returns an empty ledger.
func NewRecipientLedger() *RecipientLedger {
	return &RecipientLedger{
		sessions: make(map[string]SessionRecord),
		roles:    make(map[string]RoleRecord),
		durables: make(map[string]ServiceDurableRecord),
	}
}

// PutSession records r, replacing the session's earlier record.
func (l *RecipientLedger) PutSession(r SessionRecord) {
	r.Topics = slices.Clone(r.Topics)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions[r.SessionID] = r
}

// PutRole records r, replacing the role's earlier record.
func (l *RecipientLedger) PutRole(r RoleRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roles[r.Role] = r
}

// PutServiceDurable records r, replacing the durable's earlier record.
func (l *RecipientLedger) PutServiceDurable(r ServiceDurableRecord) {
	r.FilterSubjects = slices.Clone(r.FilterSubjects)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.durables[r.Name] = r
}

// ExcludeSubjects declares that no session receives a message whose subject pattern matches: a
// subject the build under test does not advertise, or one a case excludes. Each session that would
// follow such a message is recorded excluded under reason.
func (l *RecipientLedger) ExcludeSubjects(pattern, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.excluded = append(l.excluded, subjectExclusion{pattern, reason})
}

// EligibleRecipients is msg's eligible recipients by the ledger's state now.
//
// A role message (RecipientKind RecipientRole) is a role recipient alone: on its holder's agent
// subject it reaches that holder when a role record names the holder, and on a role's kept lane it
// reaches the role's next holder when the role keeps copies; it reaches no session as a session.
// Every other message reaches each session whose topics match its subject by NATS wildcards, or
// whose own agent subject it is in either form, except on the listener's own lanes (kept, resume,
// takeover), which no session follows, and on a declared excluded subject. A session reached
// receives when it is not the sender and its row is valid and within its lifetime. Every message
// reaches each active service durable whose filter takes it, and no session consumer or
// passed-over consumer, nor one without a durable name.
func (l *RecipientLedger) EligibleRecipients(msg StoredMessage) EligibleResult {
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
	l.durableRecipients(msg, &result)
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
	own, direct := agentSubjectSession(msg.Subject)
	for _, id := range slices.Sorted(maps.Keys(l.sessions)) {
		r := l.sessions[id]
		if !(direct && own == id) && !slices.ContainsFunc(r.Topics, func(topic string) bool { return subjectMatches(topic, msg.Subject) }) {
			continue
		}
		switch {
		case reason != "":
			result.exclude(RecipientSession, id, reason)
		case id == msg.SenderSession:
			result.exclude(RecipientSession, id, exclusionSender)
		default:
			if why := rowExclusion(r, msg.StoredAt); why != "" {
				result.exclude(RecipientSession, id, why)
			} else {
				result.add(RecipientSession, id)
			}
		}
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
	switch {
	case !direct:
		result.exclude(RecipientRole, msg.Subject, exclusionPrivateLane)
	case holder == msg.SenderSession:
		result.exclude(RecipientRole, holder, exclusionSender)
	case !l.holdsRole(holder):
		result.exclude(RecipientRole, holder, exclusionNotRoleHolder)
	default:
		r, ok := l.sessions[holder]
		if !ok {
			result.exclude(RecipientRole, holder, exclusionUnknown)
		} else if why := rowExclusion(r, msg.StoredAt); why != "" {
			result.exclude(RecipientRole, holder, why)
		} else {
			result.add(RecipientRole, holder)
		}
	}
}

func (l *RecipientLedger) holdsRole(session string) bool {
	for _, r := range l.roles {
		if r.HolderSessionID == session {
			return true
		}
	}
	return false
}

func (l *RecipientLedger) durableRecipients(msg StoredMessage, result *EligibleResult) {
	for _, name := range slices.Sorted(maps.Keys(l.durables)) {
		d := l.durables[name]
		if len(d.FilterSubjects) > 0 && !slices.ContainsFunc(d.FilterSubjects, func(filter string) bool { return subjectMatches(filter, msg.Subject) }) {
			continue
		}
		switch {
		case !d.Active:
			result.exclude(RecipientServiceDurable, name, exclusionInactive)
		case name == "":
			result.exclude(RecipientServiceDurable, name, exclusionEphemeral)
		case strings.HasPrefix(name, sessionConsumerNamePrefix):
			result.exclude(RecipientServiceDurable, name, exclusionSessionDurable)
		case strings.HasPrefix(name, passedOverConsumerNamePrefix):
			result.exclude(RecipientServiceDurable, name, exclusionPassedOver)
		default:
			result.add(RecipientServiceDurable, name)
		}
	}
}

const (
	sessionConsumerNamePrefix    = "s-"
	passedOverConsumerNamePrefix = "p-"
)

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
	r.Recipients = append(r.Recipients, Recipient{kind, id})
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
