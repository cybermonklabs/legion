package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A session's transfer key, <sid> in the envoy_transfers bucket, which only the move tool writes,
// the topic keys t.<tkey>.<topic> of its followed subjects, and the reason of the Cipher transition
// a move appends: the twins of packages/contracts' decodeEnvoyTransfer, encodeEnvoyTransfer,
// envoyTransferTopicKey, envoyTransitionReason and parseEnvoyTransitionReason, which
// fixtures/envoy-native/transfer.json holds both to. A transfer state is JSON in the context
// records' rules: v first, no white space, digests of 64 lowercase hexadecimal characters, ids of
// 32, whole numbers in decimal, times in their canonical text (canonicalTime), and every other
// string a word of this package.

// Transfer is a session's transfer key. Every state holds the transfer id (128 random bits as 32
// lowercase hexadecimal characters), the session, the SHA-256 of the source stream's identity and
// the target profile. Commit is set exactly for TransferCommitted, TransferOpen and
// TransferActivated, and RoleCut exactly for TransferOpen and TransferActivated.
type Transfer struct {
	State      TransferState
	TransferID string
	SessionID  string
	// SourceStream is the SHA-256 of the source stream's identity (TransferDigest), since no rule
	// bounds a stream identity's length.
	SourceStream string
	Profile      TransferProfile
	Commit       *TransferCommit
	// RoleCut is the identity of the role-side cut for the session's cohort, as the role side
	// names it.
	RoleCut string
}

// TransferProfile is a transfer's target profile: its name (TransferProfileLegacy or
// TransferProfileNative) and the SHA-256 of its version (TransferDigest), since no rule bounds a
// profile version's length.
type TransferProfile struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// TransferCommit is what a committed transfer adds: its start, the topic digest of each of the
// session's followed subjects and the Cipher transition's identity. Each followed subject has one
// eligibility interval, the sources after Start, and its own topic key (TransferTopicKey).
type TransferCommit struct {
	// Start is the legacy consumer's acknowledgement floor, or, where Reason is set, the source
	// stream's retained start.
	Start uint64
	// Reason says why no floor is known (FloorUnknownConsumerMissing, FloorUnknownExpired or
	// FloorUnknownStreamReplaced); empty when Start is the floor.
	Reason FloorUnknownReason
	// Topics are the topic digests (TopicDigest) of the session's followed subjects, each once.
	Topics     []string
	Transition TransitionIdentity
}

// FloorUnknown reports whether the start is the retained start of an unknown floor.
func (c TransferCommit) FloorUnknown() bool {
	return c.Reason != ""
}

// TransitionIdentity is the identity of the Cipher transition a forward move appended: its place
// in the chain, its link digest (64 lowercase hexadecimal characters) and its commit time.
type TransitionIdentity struct {
	Place uint64
	Link  string
	At    time.Time
}

type transitionWire struct {
	Place uint64 `json:"place"`
	Link  string `json:"link"`
	At    string `json:"at"`
}

// transferWire is a transfer as the bucket stores it, in its one field order.
type transferWire struct {
	V            int                `json:"v"`
	State        TransferState      `json:"state"`
	Transfer     string             `json:"transfer"`
	Session      string             `json:"session"`
	SourceStream string             `json:"source_stream"`
	Profile      TransferProfile    `json:"profile"`
	Start        *uint64            `json:"start,omitempty"`
	FloorUnknown *bool              `json:"floor_unknown,omitempty"`
	Reason       FloorUnknownReason `json:"reason,omitempty"`
	Topics       *[]string          `json:"topics,omitempty"`
	Transition   *transitionWire    `json:"transition,omitempty"`
	RoleCut      string             `json:"role_cut,omitempty"`
}

// TransferDigest is the SHA-256 of value's bytes in lowercase hexadecimal: how a transfer state
// names its source stream's identity (Transfer.SourceStream) and its target profile's version
// (TransferProfile.Version). A value that is not UTF-8 is refused, as the TypeScript twin,
// envoyTransferDigest, refuses a lone surrogate.
func TransferDigest(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("native: %q is not UTF-8", value)
	}
	return plainDigest(value), nil
}

// TransferKey is the key of a session's transfer: the session id alone, never a project token.
func TransferKey(sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return sid, nil
}

// checkTransferID refuses transferID unless it is 128 random bits as 32 lowercase hexadecimal
// characters.
func checkTransferID(transferID string) error {
	if !isRandomID(transferID) {
		return fmt.Errorf("native: %q is not a transfer id", transferID)
	}
	return nil
}

// TransferTkey is a transfer's tkey: textDigest of TransferKeyTag over the session id and the
// transfer id, which every topic key of the transfer holds.
func TransferTkey(sid, transferID string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if err := checkTransferID(transferID); err != nil {
		return "", err
	}
	return textDigest(TransferKeyTag, sid, transferID)
}

// TransferTopicKey is the topic key of one followed subject of a transfer, t.<tkey>.<topic>, where
// topic is the subject's topic digest (TopicDigest): 131 bytes, and 151 as a subject
// (TransferTopicKeySubject), whatever the session id's length. Its value is the subject
// (DecodeTransferTopic).
func TransferTopicKey(sid, transferID, topic string) (string, error) {
	if !isDigestHex(topic) {
		return "", fmt.Errorf("native: %q is not a topic digest", topic)
	}
	tkey, err := TransferTkey(sid, transferID)
	if err != nil {
		return "", err
	}
	return TransferTopicKeyToken + "." + tkey + "." + topic, nil
}

// TransferTopicKeySubject is the subject of a transfer's topic key in the envoy_transfers bucket,
// $KV.envoy_transfers.t.<tkey>.<topic>, 151 bytes.
func TransferTopicKeySubject(sid, transferID, topic string) (string, error) {
	key, err := TransferTopicKey(sid, transferID, topic)
	return keySubject(TransfersBucket, key, err)
}

// DecodeTransferTopic reads the value of a transfer's topic key of topic: the followed subject,
// refused unless it is a subject under notifications. of at most SubjectMaxBytes whose topic
// digest is topic.
func DecodeTransferTopic(value []byte, topic string) (string, error) {
	subject := string(value)
	if !ValidFollowedSubject(subject) {
		return "", fmt.Errorf("native: transfer topic: %q is not a subject under notifications.", subject)
	}
	if digest, err := TopicDigest(subject); err != nil || digest != topic {
		return "", fmt.Errorf("native: transfer topic: the subject's topic digest is not %q", topic)
	}
	return subject, nil
}

// TransitionReason is the reason of the Cipher transition a move appends for transferID.
func TransitionReason(transferID string) (string, error) {
	if err := checkTransferID(transferID); err != nil {
		return "", err
	}
	return TransferReasonPrefix + transferID, nil
}

// ParseTransitionReason is the transfer id a transition's reason names, and false for a reason of
// any other form, which names no transfer.
func ParseTransitionReason(reason string) (string, bool) {
	transferID, found := strings.CutPrefix(reason, TransferReasonPrefix)
	if !found || !isRandomID(transferID) {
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

// EncodeTransfer writes t as the bucket stores it, its fields in the order v, state, transfer,
// session, source_stream, profile (name, version), start, floor_unknown, reason, topics,
// transition (place, link, at) and role_cut, each one its state carries. It refuses what
// DecodeTransfer refuses, a commit or a role-side cut its state does not carry among them, so the
// move tool stores no value a reader cannot read.
func EncodeTransfer(t Transfer) ([]byte, error) {
	wire := transferWire{
		V:            TransferVersion,
		State:        t.State,
		Transfer:     t.TransferID,
		Session:      t.SessionID,
		SourceStream: t.SourceStream,
		Profile:      t.Profile,
		RoleCut:      t.RoleCut,
	}
	texts := []string{string(t.State), t.TransferID, t.SessionID, t.SourceStream, t.Profile.Name, t.Profile.Version, t.RoleCut}
	if c := t.Commit; c != nil {
		floorUnknown := c.FloorUnknown()
		topics := c.Topics
		if topics == nil {
			topics = []string{}
		}
		wire.Start, wire.FloorUnknown, wire.Reason, wire.Topics = &c.Start, &floorUnknown, c.Reason, &topics
		wire.Transition = &transitionWire{Place: c.Transition.Place, Link: c.Transition.Link, At: canonicalTime(c.Transition.At)}
		texts = append(texts, string(c.Reason), c.Transition.Link)
		texts = append(texts, c.Topics...)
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
// reason, and a reason comes with nothing else. An encoding past TransferMaxBytes is refused.
func DecodeTransfer(raw []byte) (Transfer, error) {
	r := readRecord("transfer", raw, TransferMaxBytes)
	r.version(TransferVersion)
	var t Transfer
	if r.decode("state", &t.State, "a string") && !slices.Contains(transferStates, t.State) {
		r.fail("state %q is no transfer state", t.State)
	}
	if r.failed() != nil {
		return Transfer{}, r.failed()
	}
	commitFields := []string{"start", "floor_unknown", "topics", "transition"}
	for _, key := range append(append(commitFields, "reason"), "role_cut") {
		allowed := committed(t.State)
		if key == "role_cut" {
			allowed = opened(t.State)
		}
		if !allowed && r.has(key) {
			r.fail("a %s state carries %s", t.State, key)
		}
	}
	required := []string{"v", "state", "transfer", "session", "source_stream", "profile"}
	var optional []string
	if committed(t.State) {
		required, optional = append(required, commitFields...), []string{"reason"}
	}
	if opened(t.State) {
		required = append(required, "role_cut")
	}
	r.keys(required, optional...)
	t.TransferID = r.matching("transfer", isRandomID, "a transfer id")
	t.SessionID = r.session("session")
	t.SourceStream = r.matching("source_stream", isDigestHex, "a SHA-256 digest of the source stream's identity")
	if r.failed() == nil {
		profile := r.object("profile", r.fields["profile"])
		profile.keys([]string{"name", "version"})
		t.Profile = TransferProfile{
			Name:    profile.word("name", transferProfiles),
			Version: profile.matching("version", isDigestHex, "a SHA-256 digest of the profile's version"),
		}
	}
	if committed(t.State) {
		t.Commit = decodeTransferCommit(r)
	}
	if opened(t.State) {
		t.RoleCut = r.visibleText("role_cut", TransferRoleCutMaxBytes, "a role-side cut's identity")
	}
	if err := r.failed(); err != nil {
		return Transfer{}, err
	}
	return t, nil
}

func decodeTransferCommit(r *recordReader) *TransferCommit {
	c := &TransferCommit{Start: r.integer("start", JSONSequenceMax)}
	floorUnknown := r.boolean("floor_unknown")
	if r.failed() == nil && floorUnknown != r.has("reason") {
		r.fail("floor_unknown and reason come together")
	}
	if floorUnknown {
		var reason string
		if r.decode("reason", &reason, "a string") && !slices.Contains(floorUnknownReasons, FloorUnknownReason(reason)) {
			r.fail("reason %q is none of %v", reason, floorUnknownReasons)
		}
		c.Reason = FloorUnknownReason(reason)
	}
	c.Topics = decodeTransferTopics(r)
	if r.failed() == nil {
		transition := r.object("transition", r.fields["transition"])
		transition.keys([]string{"place", "link", "at"})
		c.Transition = TransitionIdentity{
			Place: transition.integer("place", JSONSequenceMax),
			Link:  transition.matching("link", isDigestHex, "a digest of 64 lowercase hexadecimal characters"),
			At:    transition.time("at"),
		}
	}
	return c
}

// decodeTransferTopics reads a committed transfer's topic digests: each once, at most
// TransferMaxTopics.
func decodeTransferTopics(r *recordReader) []string {
	values := r.array("topics")
	if r.failed() == nil && len(values) > TransferMaxTopics {
		r.fail("more than %d topics", TransferMaxTopics)
	}
	if r.failed() != nil {
		return nil
	}
	topics := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for i, value := range values {
		var topic string
		if IsJSONNull(value) || json.Unmarshal(value, &topic) != nil || !isDigestHex(topic) {
			r.fail("topics[%d] is not a topic digest of 64 lowercase hexadecimal characters", i)
			return nil
		}
		if _, named := seen[topic]; named {
			r.fail("topic %s is named twice", topic)
			return nil
		}
		seen[topic] = struct{}{}
		topics = append(topics, topic)
	}
	return topics
}

// ValidFollowedSubject reports whether subject is a followed subject: a NATS subject under
// notifications. of at most the bus's longest, whose tokens are non-empty, with '*' and '>' only as
// whole tokens and '>' only last, and with no white space or control character. The TypeScript twin
// is isFollowedSubject in packages/contracts' src/envoy-native-records.ts.
func ValidFollowedSubject(subject string) bool {
	if !strings.HasPrefix(subject, "notifications.") || len(subject) > SubjectMaxBytes || !utf8.ValidString(subject) {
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
