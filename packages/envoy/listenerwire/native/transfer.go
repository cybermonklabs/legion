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

type Transfer struct {
	State        TransferState
	TransferID   string
	SessionID    string
	SourceStream string
	Profile      TransferProfile
	Commit       *TransferCommit
	RoleCut      string
}

type TransferProfile struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type TransferCommit struct {
	Start      uint64
	Reason     FloorUnknownReason
	Topics     []string
	Transition TransitionIdentity
}

func (c TransferCommit) FloorUnknown() bool {
	return c.Reason != ""
}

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

func TransferDigest(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("native: %q is not UTF-8", value)
	}
	return plainDigest(value), nil
}

func TransferKey(sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return sid, nil
}

// ValidTransferID reports whether id is a move's id: 32 lower-case hexadecimal characters.
func ValidTransferID(id string) bool {
	return isRandomID(id)
}

// ValidLink reports whether link is the id of a session's stored path: 64 lower-case hexadecimal
// characters.
func ValidLink(link string) bool {
	return isDigestHex(link)
}

func checkTransferID(transferID string) error {
	if !isRandomID(transferID) {
		return fmt.Errorf("native: %q is not a transfer id", transferID)
	}
	return nil
}

func TransferTkey(sid, transferID string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if err := checkTransferID(transferID); err != nil {
		return "", err
	}
	return textDigest(TransferKeyTag, sid, transferID)
}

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

func TransferTopicKeySubject(sid, transferID, topic string) (string, error) {
	key, err := TransferTopicKey(sid, transferID, topic)
	return keySubject(TransfersBucket, key, err)
}

func DecodeTransferTopic(value []byte, topic string) (string, error) {
	subject := string(value)
	if !validFollowedSubject(subject) {
		return "", fmt.Errorf("native: transfer topic: %q is not a followed subject", subject)
	}
	if digest, err := TopicDigest(subject); err != nil || digest != topic {
		return "", fmt.Errorf("native: transfer topic: the subject's topic digest is not %q", topic)
	}
	return subject, nil
}

func TransitionReason(transferID string) (string, error) {
	if err := checkTransferID(transferID); err != nil {
		return "", err
	}
	return TransferReasonPrefix + transferID, nil
}

func ParseTransitionReason(reason string) (string, bool) {
	transferID, found := strings.CutPrefix(reason, TransferReasonPrefix)
	if !found || !isRandomID(transferID) {
		return "", false
	}
	return transferID, true
}

func committed(state TransferState) bool {
	return state == TransferCommitted || state == TransferOpen || state == TransferActivated
}

func opened(state TransferState) bool {
	return state == TransferOpen || state == TransferActivated
}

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
		if isJSONNull(value) || json.Unmarshal(value, &topic) != nil || !isDigestHex(topic) {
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

func validFollowedSubject(subject string) bool {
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
