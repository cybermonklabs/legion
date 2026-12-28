package envoyload

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The changes a FollowChange can be.
const (
	// ChangeFollow: the session follows Topics and nothing else.
	ChangeFollow = "follow"
	// ChangeUnfollow: the session gives Topics up.
	ChangeUnfollow = "unfollow"
	// ChangeStop: the session stopped. The listener keeps what it follows.
	ChangeStop = "stop"
)

// FollowChange is one call that changed what a session follows. AnsweredAt is nil for a call that
// the listener refused or did not answer: from AskedAt on, the session may follow each topic that
// the call changes or not, until a later call of the session is answered.
type FollowChange struct {
	SessionID  string     `json:"session_id"`
	Change     string     `json:"change"`
	Topics     []string   `json:"topics"`
	AskedAt    time.Time  `json:"asked_at"`
	AnsweredAt *time.Time `json:"answered_at"`
}

// The changes a RoleClaim can be.
const (
	// ChangeClaim: the session takes the role, whoever holds it.
	ChangeClaim = "claim"
	// ChangeHandBack: the session gives the role up. A role that another session holds stays with it.
	ChangeHandBack = "hand_back"
)

// RoleClaim is one call that changes who holds a role. AnsweredAt is nil for a call that the
// listener refused or did not answer: from AskedAt on, the listener may have carried it out or not,
// until a later claim of the role is answered.
type RoleClaim struct {
	Role       string     `json:"role"`
	Change     string     `json:"change"`
	SessionID  string     `json:"session_id"`
	AskedAt    time.Time  `json:"asked_at"`
	AnsweredAt *time.Time `json:"answered_at"`
}

func (c RoleClaim) effective() time.Time {
	if c.AnsweredAt != nil {
		return *c.AnsweredAt
	}
	return c.AskedAt
}

// SessionAbsence is one time in which a session read none of its messages: the run made it absent
// or revoked its credential. Until is nil where it did not read again.
type SessionAbsence struct {
	SessionID string     `json:"session_id"`
	From      time.Time  `json:"from"`
	Until     *time.Time `json:"until"`
}

// RecipientChanges are the harness's own record of who followed what, who held which role and who
// read, over a whole run. With the messages that the stream stored and those that each session
// received, they give every delivery count of the run again.
type RecipientChanges struct {
	Follows  []FollowChange   `json:"follows"`
	Claims   []RoleClaim      `json:"role_claims"`
	Absences []SessionAbsence `json:"absences"`
}

func (c RecipientChanges) asOf(at time.Time) RecipientChanges {
	known := RecipientChanges{Follows: []FollowChange{}, Claims: []RoleClaim{}, Absences: []SessionAbsence{}}
	for _, follow := range c.Follows {
		if follow.AskedAt.After(at) {
			continue
		}
		if follow.AnsweredAt != nil && follow.AnsweredAt.After(at) {
			follow.AnsweredAt = nil
		}
		known.Follows = append(known.Follows, follow)
	}
	for _, claim := range c.Claims {
		if claim.AskedAt.After(at) {
			continue
		}
		if claim.AnsweredAt != nil && claim.AnsweredAt.After(at) {
			claim.AnsweredAt = nil
		}
		known.Claims = append(known.Claims, claim)
	}
	for _, away := range c.Absences {
		if away.From.After(at) {
			continue
		}
		if away.Until != nil && away.Until.After(at) {
			away.Until = nil
		}
		known.Absences = append(known.Absences, away)
	}
	return known
}

func (c RecipientChanges) ledger() *RecipientLedger {
	l := NewRecipientLedger()
	for _, follow := range c.Follows {
		switch follow.Change {
		case ChangeFollow:
			l.askFollow(follow.SessionID, follow.Topics, follow.AskedAt)
			if follow.AnsweredAt != nil {
				l.follow(follow.SessionID, follow.Topics, *follow.AnsweredAt)
			}
		case ChangeUnfollow:
			l.askUnfollow(follow.SessionID, follow.Topics, follow.AskedAt)
			if follow.AnsweredAt != nil {
				l.unfollow(follow.SessionID, follow.Topics, *follow.AnsweredAt)
			}
		case ChangeStop:
			if follow.AnsweredAt != nil {
				l.stop(follow.SessionID, follow.AskedAt, *follow.AnsweredAt)
			}
		}
	}
	for _, claim := range c.Claims {
		call := l.askRole(claim.Role, claim.Change, claim.SessionID, claim.AskedAt)
		if claim.AnsweredAt != nil {
			l.roleAnswered(call, *claim.AnsweredAt)
		}
	}
	return l
}

func (c RecipientChanges) absences() sessionAbsences {
	absences := sessionAbsences{}
	for _, away := range c.Absences {
		span := absence{from: away.From}
		if away.Until != nil {
			span.until = *away.Until
		}
		absences[away.SessionID] = append(absences[away.SessionID], span)
	}
	return absences
}

func (a sessionAbsences) record() []SessionAbsence {
	record := []SessionAbsence{}
	for _, session := range slices.Sorted(maps.Keys(a)) {
		for _, away := range a[session] {
			entry := SessionAbsence{SessionID: session, From: wallTime(away.from)}
			if !away.until.IsZero() {
				entry.Until = new(wallTime(away.until))
			}
			record = append(record, entry)
		}
	}
	return record
}

func (l *RecipientLedger) changes() RecipientChanges {
	l.mu.Lock()
	defer l.mu.Unlock()
	claims := make([]RoleClaim, len(l.roleClaims))
	for i, claim := range l.roleClaims {
		claims[i] = *claim
	}
	return RecipientChanges{Follows: append([]FollowChange{}, l.followChanges...), Claims: claims, Absences: l.absences.record()}
}

type askedChange struct {
	FollowChange
	at int
}

func (l *RecipientLedger) asked(change FollowChange, changed bool) {
	change.AskedAt = wallTime(change.AskedAt)
	asked := askedChange{change, -1}
	if changed {
		asked.at = len(l.followChanges)
		l.followChanges = append(l.followChanges, change)
	}
	l.lastAsked[change.SessionID] = asked
}

func (l *RecipientLedger) answered(id string, at time.Time, changed bool) {
	asked, found := l.lastAsked[id]
	delete(l.lastAsked, id)
	if !found || asked.at < 0 && !changed {
		return
	}
	if asked.at < 0 {
		asked.at = len(l.followChanges)
		l.followChanges = append(l.followChanges, asked.FollowChange)
	}
	l.followChanges[asked.at].AnsweredAt = new(wallTime(at))
}

func wallTime(at time.Time) time.Time { return at.Round(0).UTC() }

func (l *RecipientLedger) reaches(subject string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, _, kept := bus.ParseKeptRoleSubject(subject); kept || len(l.exact[subject]) > 0 {
		return true
	}
	if session, direct := agentSubjectSession(subject); direct && len(l.sessions[session]) > 0 {
		return true
	}
	for topic := range l.wildcard {
		if subjectMatches(topic, subject) {
			return true
		}
	}
	return false
}

func followedMessages(stored []StoredMessage, frames []FrameTranscript, ledger *RecipientLedger) (followed []StoredMessage, others map[string]int) {
	followed, others = []StoredMessage{}, map[string]int{}
	received := make(map[uint64]bool, len(frames))
	for _, frame := range frames {
		received[frame.StreamSeq] = true
	}
	reached := map[string]bool{}
	for _, message := range stored {
		reaches, known := reached[message.Subject]
		if !known {
			reaches = ledger.reaches(message.Subject)
			reached[message.Subject] = reaches
		}
		if reaches || received[message.StreamSeq] || message.RecipientKind == RecipientRole || message.Control {
			followed = append(followed, message)
			continue
		}
		others[message.Subject]++
	}
	return followed, others
}
