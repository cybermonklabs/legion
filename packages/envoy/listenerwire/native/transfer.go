package native

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A session's transfer key, <sid> in the envoy_transfers bucket, which only the move tool writes,
// and the reason of the Cipher transition a move appends: the twins of packages/contracts'
// decodeEnvoyTransfer, envoyTransitionReason and parseEnvoyTransitionReason, which
// fixtures/envoy-native/transfer.json holds both to.

// Transfer is a session's transfer key. Every state holds the transfer id (128 random bits as 32
// lowercase hexadecimal characters), the session, the source stream's identity and the target
// profile's name and version. Commit is set exactly for TransferCommitted, TransferOpen and
// TransferActivated, and RoleCut exactly for TransferOpen and TransferActivated.
type Transfer struct {
	State                TransferState
	TransferID           string
	SessionID            string
	SourceStreamID       string
	TargetProfile        string
	TargetProfileVersion string
	Commit               *TransferCommit
	// RoleCut is the identity of the role-side cut for the session's cohort, as the role side
	// names it.
	RoleCut string
}

// TransferCommit is what a committed transfer adds: its start, the session's followed subjects
// and the Cipher transition's identity.
type TransferCommit struct {
	// Start is the legacy consumer's acknowledgement floor, or, where FloorUnknownReason is set,
	// the retained start.
	Start uint64
	// FloorUnknownReason says why no server record supports a floor; empty when the floor is known.
	FloorUnknownReason string
	// Followed are the session's followed subjects, each once.
	Followed   []FollowedSubject
	Transition TransitionIdentity
}

// FloorUnknown reports whether the start is the retained start of an unknown floor.
func (c TransferCommit) FloorUnknown() bool {
	return c.FloorUnknownReason != ""
}

// FollowedSubject is one followed subject of a transfer and its one eligibility interval: the
// sources after After, which is at or after the transfer's start.
type FollowedSubject struct {
	Subject string `json:"subject"`
	After   uint64 `json:"after"`
}

// TransitionIdentity is the identity of the Cipher transition a forward move appended: its place
// in the chain, its link digest (64 lowercase hexadecimal characters) and its commit time.
type TransitionIdentity struct {
	Place       uint64
	Digest      string
	CommittedAt time.Time
}

// TransferRegistration is what a registration record that activates a transfer copies from its
// open state, as that record's transfer member, in the order the fields are written.
type TransferRegistration struct {
	TransferID   string            `json:"transfer_id"`
	Start        uint64            `json:"start"`
	FloorUnknown bool              `json:"floor_unknown"`
	Followed     []FollowedSubject `json:"followed"`
}

type transitionWire struct {
	Place       uint64 `json:"place"`
	Digest      string `json:"digest"`
	CommittedAt string `json:"committed_at"`
}

// transferWire is a transfer as the bucket stores it, in its one field order.
type transferWire struct {
	Protocol             int                `json:"protocol"`
	State                TransferState      `json:"state"`
	TransferID           string             `json:"transfer_id"`
	SessionID            string             `json:"session_id"`
	SourceStreamID       string             `json:"source_stream_id"`
	TargetProfile        string             `json:"target_profile"`
	TargetProfileVersion string             `json:"target_profile_version"`
	Start                *uint64            `json:"start,omitempty"`
	FloorUnknown         *bool              `json:"floor_unknown,omitempty"`
	FloorUnknownReason   string             `json:"floor_unknown_reason,omitempty"`
	Followed             *[]FollowedSubject `json:"followed,omitempty"`
	Transition           *transitionWire    `json:"transition,omitempty"`
	RoleCut              string             `json:"role_cut,omitempty"`
}

// TransferKey is the key of a session's transfer: the session id alone, never a project token.
func TransferKey(sid string) (string, error) {
	if !ValidSessionID(sid) {
		return "", fmt.Errorf("native: %q is not a session id of the native path", sid)
	}
	return sid, nil
}

// TransitionReason is the reason of the Cipher transition a move appends for transferID.
func TransitionReason(transferID string) (string, error) {
	if !transferIDPattern.MatchString(transferID) {
		return "", fmt.Errorf("native: %q is not a transfer id", transferID)
	}
	return TransferReasonPrefix + transferID, nil
}

// ParseTransitionReason is the transfer id a transition's reason names, and false for a reason of
// any other form, which names no transfer.
func ParseTransitionReason(reason string) (string, bool) {
	transferID, found := strings.CutPrefix(reason, TransferReasonPrefix)
	if !found || !transferIDPattern.MatchString(transferID) {
		return "", false
	}
	return transferID, true
}

// committed reports whether a transfer in state carries a commit, and opened whether it carries a
// role-side cut too.
func committed(state TransferState) bool {
	return state == TransferCommitted || state == TransferOpen || state == TransferActivated
}

func opened(state TransferState) bool {
	return state == TransferOpen || state == TransferActivated
}

// Registration is the transfer member of the registration record that activates t, an open
// transfer.
func (t Transfer) Registration() (TransferRegistration, error) {
	if t.State != TransferOpen || t.Commit == nil {
		return TransferRegistration{}, fmt.Errorf("native: a %s transfer activates no registration", t.State)
	}
	return TransferRegistration{
		TransferID:   t.TransferID,
		Start:        t.Commit.Start,
		FloorUnknown: t.Commit.FloorUnknown(),
		Followed:     append([]FollowedSubject{}, t.Commit.Followed...),
	}, nil
}

// EncodeTransfer writes t as the bucket stores it. It refuses what DecodeTransfer refuses, a
// commit or a role-side cut its state does not carry among them, so the move tool stores no value
// a reader cannot read.
func EncodeTransfer(t Transfer) ([]byte, error) {
	wire := transferWire{
		Protocol:             TransferProtocol,
		State:                t.State,
		TransferID:           t.TransferID,
		SessionID:            t.SessionID,
		SourceStreamID:       t.SourceStreamID,
		TargetProfile:        t.TargetProfile,
		TargetProfileVersion: t.TargetProfileVersion,
		RoleCut:              t.RoleCut,
	}
	texts := []string{string(t.State), t.TransferID, t.SessionID, t.SourceStreamID, t.TargetProfile, t.TargetProfileVersion, t.RoleCut}
	if c := t.Commit; c != nil {
		floorUnknown := c.FloorUnknown()
		followed := append([]FollowedSubject{}, c.Followed...)
		wire.Start, wire.FloorUnknown, wire.FloorUnknownReason, wire.Followed = &c.Start, &floorUnknown, c.FloorUnknownReason, &followed
		wire.Transition = &transitionWire{Place: c.Transition.Place, Digest: c.Transition.Digest, CommittedAt: canonicalTime(c.Transition.CommittedAt)}
		texts = append(texts, c.FloorUnknownReason, c.Transition.Digest)
		for _, f := range c.Followed {
			texts = append(texts, f.Subject)
		}
	}
	raw, err := encodeRecord(wire, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeTransfer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeTransfer reads a session's transfer key. A prepared or aborted state carries no start,
// transition or role-side cut; a committed state carries the start and the transition and no
// role-side cut; an open or activated state carries all three; floor_unknown true carries its
// reason, and a reason comes with nothing else. An encoding past TransferValueMaxBytes is refused.
func DecodeTransfer(raw []byte) (Transfer, error) {
	r := readRecord("transfer", raw, TransferValueMaxBytes)
	r.protocol(TransferProtocol)
	var t Transfer
	if r.decode("state", &t.State, "a string") && !slices.Contains([]TransferState{TransferPrepared, TransferCommitted, TransferOpen, TransferActivated, TransferAborted}, t.State) {
		r.fail("state %q is no transfer state", t.State)
	}
	if r.failed() != nil {
		return Transfer{}, r.failed()
	}
	commitFields := []string{"start", "floor_unknown", "followed", "transition"}
	for _, key := range append(append(commitFields, "floor_unknown_reason"), "role_cut") {
		allowed := committed(t.State)
		if key == "role_cut" {
			allowed = opened(t.State)
		}
		if !allowed && r.has(key) {
			r.fail("a %s state carries %s", t.State, key)
		}
	}
	required := []string{"protocol", "state", "transfer_id", "session_id", "source_stream_id", "target_profile", "target_profile_version"}
	var optional []string
	if committed(t.State) {
		required, optional = append(required, commitFields...), []string{"floor_unknown_reason"}
	}
	if opened(t.State) {
		required = append(required, "role_cut")
	}
	r.keys(required, optional...)
	t.TransferID = r.matching("transfer_id", transferIDPattern, 32, "a transfer id")
	t.SessionID = r.session("session_id")
	t.SourceStreamID = r.streamIdentity("source_stream_id")
	t.TargetProfile = r.matching("target_profile", visibleASCII, TransferTargetProfileMaxBytes, "a profile name")
	t.TargetProfileVersion = r.matching("target_profile_version", visibleASCII, TransferTargetProfileVersionMaxBytes, "a profile version")
	if committed(t.State) {
		t.Commit = decodeTransferCommit(r)
	}
	if opened(t.State) {
		t.RoleCut = r.matching("role_cut", visibleASCII, TransferRoleCutMaxBytes, "a role-side cut's identity")
	}
	if err := r.failed(); err != nil {
		return Transfer{}, err
	}
	return t, nil
}

func decodeTransferCommit(r *recordReader) *TransferCommit {
	c := &TransferCommit{Start: r.integer("start", SequenceMax)}
	floorUnknown := r.boolean("floor_unknown")
	if r.failed() == nil && floorUnknown != r.has("floor_unknown_reason") {
		r.fail("floor_unknown and floor_unknown_reason come together")
	}
	if floorUnknown {
		c.FloorUnknownReason = r.text("floor_unknown_reason", TransferFloorUnknownReasonMaxBytes, true)
	}
	c.Followed = decodeFollowed(r, c.Start)
	if r.failed() == nil {
		transition := r.object("transition", r.fields["transition"])
		transition.keys([]string{"place", "digest", "committed_at"})
		c.Transition = TransitionIdentity{
			Place:       transition.integer("place", SequenceMax),
			Digest:      transition.matching("digest", digestPattern, 64, "a digest of 64 lowercase hexadecimal characters"),
			CommittedAt: transition.time("committed_at"),
		}
	}
	return c
}

// validFollowedSubject reports whether subject is a followed subject: a NATS subject under
// notifications. of at most the bus's longest, whose tokens are non-empty, with '*' and '>' only as
// whole tokens and '>' only last, and with no white space or control character.
func validFollowedSubject(subject string) bool {
	if !strings.HasPrefix(subject, "notifications.") || len(subject) > maxSubjectBytes || !utf8.ValidString(subject) {
		return false
	}
	if strings.ContainsFunc(subject, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		switch {
		case token == "":
			return false
		case strings.Contains(token, "*") && token != "*":
			return false
		case strings.Contains(token, ">") && (token != ">" || i != len(tokens)-1):
			return false
		}
	}
	return true
}

// decodeFollowed reads the followed subjects of a transfer or of its registration: each once, each
// with an interval that begins at or after start.
func decodeFollowed(r *recordReader, start uint64) []FollowedSubject {
	values := r.array("followed")
	followed := make([]FollowedSubject, 0, len(values))
	seen := make(map[string]bool, len(values))
	for i, value := range values {
		item := r.object(fmt.Sprintf("followed[%d]", i), value)
		item.keys([]string{"subject", "after"})
		var f FollowedSubject
		if item.decode("subject", &f.Subject, "a string") && !validFollowedSubject(f.Subject) {
			item.fail("subject is not a subject under notifications.")
		}
		if seen[f.Subject] && r.failed() == nil {
			item.fail("subject %s is followed twice", f.Subject)
		}
		seen[f.Subject] = true
		if f.After = item.integer("after", SequenceMax); r.failed() == nil && f.After < start {
			item.fail("its eligibility interval begins before the start %d", start)
		}
		followed = append(followed, f)
	}
	return followed
}

// DecodeTransferRegistration reads the transfer member of a registration record that activated a
// transfer.
func DecodeTransferRegistration(raw []byte) (TransferRegistration, error) {
	r := readRecord("transfer registration", raw, TransferValueMaxBytes)
	r.keys([]string{"transfer_id", "start", "floor_unknown", "followed"})
	reg := TransferRegistration{
		TransferID:   r.matching("transfer_id", transferIDPattern, 32, "a transfer id"),
		Start:        r.integer("start", SequenceMax),
		FloorUnknown: r.boolean("floor_unknown"),
	}
	reg.Followed = decodeFollowed(r, reg.Start)
	if err := r.failed(); err != nil {
		return TransferRegistration{}, err
	}
	return reg, nil
}

// EncodeTransferRegistration writes reg as a registration record's transfer member, refusing what
// DecodeTransferRegistration refuses.
func EncodeTransferRegistration(reg TransferRegistration) ([]byte, error) {
	texts := []string{reg.TransferID}
	for _, f := range reg.Followed {
		texts = append(texts, f.Subject)
	}
	reg.Followed = append([]FollowedSubject{}, reg.Followed...)
	raw, err := encodeRecord(reg, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeTransferRegistration(raw); err != nil {
		return nil, err
	}
	return raw, nil
}
