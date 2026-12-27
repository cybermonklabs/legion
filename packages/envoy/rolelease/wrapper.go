package rolelease

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// DaemonTopicMaxBytes is the most bytes a daemon's original topic holds: contracts.SubjectMaxBytes,
// the bus's maxSubjectBytes, which is the NATS server's 4 KiB max control line less the rest of the
// longest protocol line nats.go sends. The bus refuses a longer subject before it sends it.
const DaemonTopicMaxBytes = contracts.SubjectMaxBytes

// StoredRoleWrapper holds the immutable recovery fields that a canonical role copy carries beside
// its canonical envelope: the publication id, role and project, the verified sender kind and
// route, the verified sending caller, the daemon's original topic where the canonical envelope does
// not hold it, the selected admission answer with its holder, and an imported copy's deadline
// anchor. Caller is absent exactly when Anchor is set. The canonical envelope holds the payload,
// summary and dedupe key, and the wrapper copies none of them.
type StoredRoleWrapper struct {
	PublicationID string
	Role          string
	Project       string
	SenderKind    CallerKind
	Route         SenderRoute
	Caller        *SendingCaller
	DaemonTopic   string
	Answer        SelectedAnswer
	Anchor        *ImportAnchor
}

type storedCopyWire struct {
	Envelope jsontext.Value `json:"envelope"`
	Recovery jsontext.Value `json:"recovery"`
}

type wrapperWire struct {
	PublicationID *string     `json:"publication_id,omitzero"`
	Role          *string     `json:"role,omitzero"`
	Project       *string     `json:"project,omitzero"`
	Sender        *senderWire `json:"sender,omitzero"`
	Caller        *callerWire `json:"caller,omitzero"`
	DaemonTopic   *string     `json:"daemon_topic,omitzero"`
	Answer        *answerWire `json:"answer,omitzero"`
	Anchor        *copyWire   `json:"import_anchor,omitzero"`
}

const (
	storedCopyOpen     = `{"envelope":`
	storedCopyRecovery = `,"recovery":`
	storedCopyClose    = `}`
)

// WrapperRoleMaxBytes is the longest role key that a role key's check accepts: the one whose role
// mailbox subject, native.RoleMailboxPrefix and the key, is native.SubjectMaxBytes long.
const WrapperRoleMaxBytes = native.SubjectMaxBytes - len(native.RoleMailboxPrefix)

// StoredRoleWrapperMaxBytes is the stated upper bound of a stored role copy's wrapper bytes, every
// byte of the copy apart from its canonical envelope, for a publication id of publicationIDBytes
// bytes and a verified sending caller's identity of identityBytes bytes. Every other field counts
// at its maximum: the role at WrapperRoleMaxBytes, the project at ten bytes, a session at
// native.NativeSessionIDMaxBytes, a process at native.PresenceClientInstanceIDMaxBytes, the topic at
// DaemonTopicMaxBytes, each text that can hold a quote or a backslash at twice its bytes for its
// escapes, a delivered answer with its holder and epoch pair, and the larger of the caller and the
// imported anchor, which a wrapper never holds both. The largest wrapper is a daemon's, the one kind
// of send that holds a topic.
func StoredRoleWrapperMaxBytes(publicationIDBytes, identityBytes int) int {
	const (
		kindMax       = len(CallerDaemon)
		routeMax      = len(RouteListener)
		stateMax      = len(HolderUnresponsive)
		projectMax    = 10
		generationMax = len("67108863")
		counterMax    = len("9007199254740991")
		timeMax       = len(recordTimeLayout)
	)
	caller := len(`,"caller":{"kind":"`) + kindMax + len(`","identity":"`) + 2*identityBytes +
		len(`","session":"`) + native.NativeSessionIDMaxBytes + len(`"}`)
	anchor := len(`,"import_anchor":{"stream_id":"`) + 32 + len(`","sequence":`) + counterMax +
		len(`,"stored_at":"`) + timeMax + len(`"}`)
	recovery := len(`{"publication_id":"`) + 2*publicationIDBytes +
		len(`","role":"`) + WrapperRoleMaxBytes +
		len(`","project":"`) + projectMax +
		len(`","sender":{"kind":"`) + kindMax + len(`","route":"`) + routeMax + len(`"}`) +
		max(caller, anchor) +
		len(`,"daemon_topic":"`) + 2*DaemonTopicMaxBytes + len(`"`) +
		len(`,"answer":{"outcome":"`) + len(OutcomeDelivered) +
		len(`","holder":{"session":"`) + native.NativeSessionIDMaxBytes +
		len(`","process":"`) + 2*native.PresenceClientInstanceIDMaxBytes +
		len(`","holder_state":"`) + stateMax +
		len(`","holder_generation":`) + generationMax + len(`,"holder_epoch":`) + counterMax + len(`}}`) +
		len(`}`)
	return len(storedCopyOpen) + len(storedCopyRecovery) + recovery + len(storedCopyClose)
}

// EncodeStoredRoleCopy encodes a stored role copy: the canonical envelope, byte for byte, beside the
// wrapper's recovery fields. It refuses an envelope that is not one JSON object with no surrounding
// space, and a wrapper that DecodeStoredRoleCopy would refuse.
func EncodeStoredRoleCopy(envelope []byte, wrapper StoredRoleWrapper) ([]byte, error) {
	if !envelopeObject(envelope) {
		return nil, malformed(KindStoredRoleWrapper, "", "the canonical envelope is not one JSON object with no surrounding space")
	}
	wire := wrapperWire{
		PublicationID: new(wrapper.PublicationID),
		Role:          new(wrapper.Role),
		Project:       new(wrapper.Project),
		Sender:        &senderWire{Kind: new(string(wrapper.SenderKind)), Route: new(string(wrapper.Route))},
		Caller:        callerToWire(wrapper.Caller),
		Answer:        answerToWire(&wrapper.Answer),
	}
	if wrapper.DaemonTopic != "" {
		wire.DaemonTopic = new(wrapper.DaemonTopic)
	}
	if wrapper.Anchor != nil {
		wire.Anchor = copyToWire(&StoredCopy{StreamID: wrapper.Anchor.StreamID, Sequence: wrapper.Anchor.Sequence, StoredAt: wrapper.Anchor.StoredAt})
	}
	recovery, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	data := slices.Concat([]byte(storedCopyOpen), envelope, []byte(storedCopyRecovery), recovery, []byte(storedCopyClose))
	if _, _, err := DecodeStoredRoleCopy(data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeStoredRoleCopy strictly decodes a stored role copy. It returns the canonical envelope
// unchanged, as its bytes stand in the copy, and the wrapper.
func DecodeStoredRoleCopy(data []byte) ([]byte, StoredRoleWrapper, error) {
	refuse := func(format string, args ...any) ([]byte, StoredRoleWrapper, error) {
		return nil, StoredRoleWrapper{}, malformed(KindStoredRoleWrapper, "", format, args...)
	}
	if !utf8.Valid(data) {
		return refuse("the copy is not UTF-8")
	}
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	var outer storedCopyWire
	if err := json.UnmarshalDecode(dec, &outer, json.RejectUnknownMembers(true)); err != nil {
		return refuse("%w", err)
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return refuse("text follows the JSON value")
	}
	if !envelopeObject(outer.Envelope) {
		return refuse("member \"envelope\" is missing or not a JSON object")
	}
	if outer.Recovery == nil {
		return refuse("member \"recovery\" is missing")
	}
	var wire wrapperWire
	if err := decodeStrict(KindStoredRoleWrapper, "", outer.Recovery, &wire); err != nil {
		return nil, StoredRoleWrapper{}, err
	}
	c := recordCheck{kind: KindStoredRoleWrapper}
	wrapper := StoredRoleWrapper{
		PublicationID: c.text("publication_id", wire.PublicationID),
		Role:          c.text("role", wire.Role),
		Project:       c.text("project", wire.Project),
		Caller:        callerFromWire(&c, "caller", wire.Caller),
	}
	if c.present("sender", wire.Sender != nil) {
		wrapper.SenderKind = CallerKind(c.text("sender.kind", wire.Sender.Kind))
		wrapper.Route = SenderRoute(c.text("sender.route", wire.Sender.Route))
	}
	if c.present("answer", wire.Answer != nil) {
		wrapper.Answer = *answerFromWire(&c, "answer", *wire.Answer)
	}
	if wire.DaemonTopic != nil {
		wrapper.DaemonTopic = c.text("daemon_topic", wire.DaemonTopic)
	}
	if wire.Anchor != nil {
		anchor := copyFromWire(&c, "import_anchor", *wire.Anchor, keepAbsent)
		wrapper.Anchor = &ImportAnchor{StreamID: anchor.StreamID, Sequence: anchor.Sequence, StoredAt: anchor.StoredAt}
	}
	checkWrapper(&c, wrapper)
	if c.err != nil {
		return nil, StoredRoleWrapper{}, c.err
	}
	return slices.Clone([]byte(outer.Envelope)), wrapper, nil
}

func checkWrapper(c *recordCheck, w StoredRoleWrapper) {
	if c.err != nil {
		return
	}
	switch {
	case !isRecordText(w.PublicationID):
		c.fail("member \"publication_id\" is no publication id")
	case !isRoleKeyToken(w.Role):
		c.fail("member \"role\" is %q, no role key", w.Role)
	case !isProjectToken(w.Project):
		c.fail("member \"project\" is %q, no project", w.Project)
	case !w.SenderKind.sends():
		c.fail("member \"sender.kind\" is %q, no caller kind", w.SenderKind)
	case w.Route != RouteDirect && w.Route != RouteListener:
		c.fail("member \"sender.route\" is %q, no route", w.Route)
	case (w.Caller == nil) == (w.Anchor == nil):
		c.fail("a wrapper keeps a verified sending caller exactly when it carries no imported anchor")
	case w.Caller != nil && w.Caller.Kind != w.SenderKind:
		c.fail("the verified sending caller is of kind %q, and the sender of kind %q", w.Caller.Kind, w.SenderKind)
	case w.Answer.Outcome == OutcomeRefused:
		c.fail("a stored copy's selected answer is a refusal")
	case w.DaemonTopic != "" && w.SenderKind != CallerDaemon:
		c.fail("member \"daemon_topic\" is set on a send of kind %q", w.SenderKind)
	case w.SenderKind == CallerDaemon && w.DaemonTopic == "":
		c.fail("member \"daemon_topic\" is required for a daemon sender's notice")
	case len(w.DaemonTopic) > DaemonTopicMaxBytes || strings.ContainsFunc(w.DaemonTopic, unicode.IsSpace):
		c.fail("member \"daemon_topic\" is no subject of at most %d bytes", DaemonTopicMaxBytes)
	}
}

func envelopeObject(envelope []byte) bool {
	return len(envelope) > 1 && envelope[0] == '{' && envelope[len(envelope)-1] == '}' && jsontext.Value(envelope).IsValid()
}
