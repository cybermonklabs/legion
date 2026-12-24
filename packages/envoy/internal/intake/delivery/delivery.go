// Package delivery is a stored delivery of webhook intake: the message one attempt of the
// receiver publishes to ENVOY_INTAKE_DELIVERIES and the processor takes through its route's
// durable. Each attempt is stored under a subject of its
// own (Subject), envoy.intake.deliveries.<route>.<token>.<attempt>, and its message id
// (Nats-Msg-Id) is its route and its receipt token (MessageID), the same for every attempt, so a
// copy within the stream's duplicate window adds no copy. The sender's id itself, X-GitHub-Delivery
// or Slack's event_id, is carried in the stored message's body alone, never in a header, a
// subject, a key or an object name, each of which holds its receipt token (Identity).
// Its body is inline at or below InlineLimit, and otherwise an object of envoy_intake_bodies
// named by its route, its receipt token, its digest and the attempt id the receiver made for its
// request, so two copies of one delivery never share an object.
//
// Identity, Subject, Filter and MessageID define the receipt's identity and addressing.
package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/topology"
)

// ErrUnreadable is wrapped by Read's error for a message that is no delivery a receiver stored and
// never reads as one: its subject, its content or its headers do not read or do not agree, or its
// body is not the one its digest and its size name. An error of the body store's read of an
// object, such as nats.ErrObjectNotFound, does not wrap it.
var ErrUnreadable = errors.New("intake delivery: not a stored delivery")

// Route is the route a delivery came in on.
type Route string

// The two routes the receiver serves.
const (
	GitHub Route = topology.IntakeGitHubRoute
	Slack  Route = topology.IntakeSlackRoute
)

// Routes is both routes, so a test that walks them covers a route added later.
func Routes() []Route { return []Route{GitHub, Slack} }

// Identity is a validated route, receipt token and complete raw-body digest.
// Its zero value is not a receipt identity. Construct one with Delivery.Identity.
type Identity struct {
	route  Route
	token  string
	digest string
}

// Identity derives the receipt token from the exact sender ID and, where present, target App ID.
func (d Delivery) Identity() (Identity, error) {
	if !slices.Contains(Routes(), d.Route) {
		return Identity{}, fmt.Errorf("the receiver serves no route %q", d.Route)
	}
	if !isDigest(d.Digest) {
		return Identity{}, fmt.Errorf("the digest %q is no sha256 in lowercase hex", d.Digest)
	}
	identity := Identity{route: d.Route, digest: d.Digest}
	switch {
	case d.TargetAppID != "":
		if !d.validTargetAppID(d.TargetAppID) || d.SenderID == "" {
			return Identity{}, errors.New("its target App ID requires a GitHub integration status with a sender ID and a canonical App ID")
		}
		identity.token = appStatusToken(d.SenderID, d.TargetAppID)
	case d.SenderID != "":
		identity.token = bus.SenderToken(d.SenderID)
	case d.Route == Slack:
		identity.token = "body" + d.Digest[:28]
	default:
		return Identity{}, errors.New("the delivery has no sender's id")
	}
	return identity, nil
}

// SetTargetAppID keeps only the target App ID used in an integration status receipt.
func (d *Delivery) SetTargetAppID(id string) {
	d.TargetAppID = ""
	if d.validTargetAppID(id) {
		d.TargetAppID = id
	}
}

func (d Delivery) validTargetAppID(id string) bool {
	return d.Route == GitHub && d.Event == "status" && d.TargetType == "integration" && contracts.IsGithubAppID(id)
}

const statusPrefix = "stat"

func appStatusToken(senderID, appID string) string {
	// Each decimal byte length and colon mark the exact end of the next field,
	// even for sender IDs containing punctuation or invalid UTF-8.
	h := sha256.New()
	var length [21]byte
	for _, field := range [...]string{senderID, appID} {
		prefix := strconv.AppendInt(length[:0], int64(len(field)), 10)
		_, _ = h.Write(append(prefix, ':'))
		_, _ = h.Write([]byte(field))
	}
	var sum [sha256.Size]byte
	var token [tokenLength]byte
	copy(token[:], statusPrefix)
	hex.Encode(token[len(statusPrefix):], h.Sum(sum[:0])[:14])
	return string(token[:])
}

// Route is the verified request's route.
func (identity Identity) Route() Route { return identity.route }

// Token is the receipt's fixed-width token, shared by every attempt.
func (identity Identity) Token() string { return identity.token }

// tokenLength is the width in ASCII bytes of every receipt-token variant.
const tokenLength = 32

// ValidToken checks only the route-aware token grammar, not its relation to content.
// Both routes admit 32 lowercase-hex bytes. Slack also admits body and GitHub stat,
// each followed by 28 lowercase-hex bytes.
func ValidToken(route Route, token string) bool {
	if !slices.Contains(Routes(), route) || len(token) != tokenLength {
		return false
	}
	return lowerHex(token) ||
		((route == Slack && token[:4] == "body" || route == GitHub && token[:4] == statusPrefix) && lowerHex(token[4:]))
}

// Subject is the subject one attempt of the receiver stores a delivery under:
// envoy.intake.deliveries.<route>.<token>.<attempt>.
func Subject(identity Identity, attempt string) string {
	return bus.IntakeDeliverySubjects + "." + string(identity.route) + "." + identity.token + "." + attempt
}

// Filter is the subject filter of route's durable: every attempt of every delivery of the route.
func Filter(route Route) string {
	return bus.IntakeDeliverySubjects + "." + string(route) + ".>"
}

// MessageID is <route>.<token>, shared by every attempt within the duplicate window.
// Equal supplied IDs on the two routes never meet.
func MessageID(identity Identity) string { return string(identity.route) + "." + identity.token }

// Durable is the name of route's durable on the delivery stream, which Filter filters.
func Durable(route Route) string {
	if route == Slack {
		return bus.IntakeSlackDurable
	}
	return bus.IntakeGitHubDurable
}

// HookLabel is the hook label of a signed GitHub request: its X-GitHub-Hook-ID as GitHub sent it,
// the webhook's id, which the hook list keys each hook on. The receiver stores it with the
// delivery and counts the delivery under it, and the processor looks it up on its hook list; the
// target type is no part of it, and the receiver's "intake stored" line carries
// X-GitHub-Hook-Installation-Target-Type and X-GitHub-Hook-ID apart, as GitHub sent them.
func HookLabel(hookID string) string { return hookID }

// InlineLimit is the largest body a stored delivery carries inline; a larger one is an object.
const InlineLimit = topology.IntakeInlineLimit

// LargestMessage is the most bytes a stored delivery's message takes, its header block and its
// content together: the delivery stream's largest message, which equals nats-server's default
// max_payload, past which nats.go refuses a publish before it sends it (nats.go v1.55.0 publish
// counts the header block and the data alike). Only a Slack delivery reaches it, through its
// content's sender's id, which Slack bounds nowhere; GitHub's sender's id is a request header.
const LargestMessage = topology.IntakeLargestMessage

// Delivery is one stored delivery.
type Delivery struct {
	// Route is the route it came in on.
	Route Route
	// Attempt is the id the receiver made for the request that stored it.
	Attempt string
	// Hook is the hook label the receiver gave it (HookLabel): the bare X-GitHub-Hook-ID of a
	// signed GitHub request, with no target type; empty for a Slack event.
	Hook string
	// TargetType is X-GitHub-Hook-Installation-Target-Type, unchanged; empty for Slack.
	TargetType string
	// TargetAppID is the unchanged canonical GitHub App ID of an integration status only.
	TargetAppID string
	// Event is GitHub's X-GitHub-Event, or Slack's event type.
	Event string
	// SenderID is X-GitHub-Delivery or exact-case event_id, empty for Slack's body-token variant.
	SenderID string
	// Received is when the receiver read the request's first byte.
	Received time.Time
	// Digest is the body's sha256, in hex.
	Digest string
	// Size is the body's length in bytes.
	Size int64
	// Object names the body's object of envoy_intake_bodies; empty where the body is inline.
	Object string
	// Body is the body, inline or read back from its object.
	Body []byte
}

// ObjectName is the name of the object one attempt of the receiver puts a large body under: its
// route, its receipt token, its digest and the attempt's id,
// <route>.<token>.<digest>.<attempt>, so no sender's id of any length goes into a name, and the
// name gives the subject of the attempt that stores the delivery naming it.
func ObjectName(identity Identity, attempt string) string {
	return string(identity.route) + "." + identity.token + "." + identity.digest + "." + attempt
}

// The headers of a stored delivery beside its message id (nats.MsgIdHdr). Its route, its receipt
// token and its attempt are its subject's, and its sender's id is its content's. The hook and the
// event are absent where the delivery has none, and the object where its body is inline.
const (
	hookHeader        = "Envoy-Intake-Hook"
	targetTypeHeader  = "X-GitHub-Hook-Installation-Target-Type"
	targetAppIDHeader = "X-GitHub-Hook-Installation-Target-ID"
	eventHeader       = "Envoy-Intake-Event"
	receivedHeader    = "Envoy-Intake-Received"
	digestHeader      = "Envoy-Intake-Digest"
	sizeHeader        = "Envoy-Intake-Size"
	objectHeader      = "Envoy-Intake-Object"
)

// Message is the stream message d is stored as: its Subject, its headers, its message id and its
// body, the sender's id within it, with the body inline where it is small. Its headers are every
// header the publish sends, the stream it expects (Nats-Expected-Stream) included, so the header
// block Message counts is the one nats-server receives.
//
// The message's content is the sender's id after its length in decimal and a colon, then the body
// where it is inline: a header holds no id a sender may send whole, since nats.go trims a header
// value's white space and turns a line break into a space, and nats-server refuses a header block
// above 65,535 bytes. Message refuses a delivery the message would not give back whole: an
// invalid receipt identity, an attempt id that is no subject token, no received time, a size
// that is not its body's, a hook or an event a header would change, headers above the block
// nats-server stores, a message above LargestMessage, and an Object other than ObjectName's for a
// body above InlineLimit or any Object for one at or below it.
func (d Delivery) Message() (*nats.Msg, error) {
	return d.message(false)
}

// PrepareMessage names a large body's object and encodes the receipt with that same identity.
func (d *Delivery) PrepareMessage() (*nats.Msg, error) {
	return d.message(true)
}

func (d *Delivery) message(prepare bool) (*nats.Msg, error) {
	identity, err := d.check(prepare)
	if err != nil {
		return nil, fmt.Errorf("intake delivery: %w", err)
	}
	header := nats.Header{}
	header.Set(nats.MsgIdHdr, MessageID(identity))
	header.Set(nats.ExpectedStreamHdr, bus.IntakeDeliveriesStream)
	if d.Hook != "" {
		header.Set(hookHeader, d.Hook)
	}
	if d.TargetType != "" {
		header.Set(targetTypeHeader, d.TargetType)
	}
	if d.TargetAppID != "" {
		header.Set(targetAppIDHeader, d.TargetAppID)
	}
	if d.Event != "" {
		header.Set(eventHeader, d.Event)
	}
	header.Set(receivedHeader, d.Received.UTC().Format(time.RFC3339Nano))
	header.Set(digestHeader, d.Digest)
	header.Set(sizeHeader, strconv.FormatInt(d.Size, 10))
	inline := d.Body
	if d.Object != "" {
		header.Set(objectHeader, d.Object)
		inline = nil
	}
	block := headerBlock(header)
	if block > math.MaxUint16 {
		return nil, fmt.Errorf("intake delivery: its headers take %d bytes, above the %d bytes of a header block nats-server stores: %w", block, math.MaxUint16, ErrHeaderBlock)
	}
	length := strconv.Itoa(len(d.SenderID))
	size := len(length) + 1 + len(d.SenderID) + len(inline)
	if total := block + size; total > LargestMessage {
		return nil, fmt.Errorf("intake delivery: its message takes %d bytes, its headers %d and its content %d, above the %d bytes of the delivery stream's largest message: %w", total, block, size, LargestMessage, ErrMessageTooLarge)
	}
	data := make([]byte, 0, size)
	data = append(data, length...)
	data = append(data, ':')
	data = append(data, d.SenderID...)
	data = append(data, inline...)
	return &nats.Msg{Subject: Subject(identity, d.Attempt), Header: header, Data: data}, nil
}

// headerBlock is the length of header's block as nats.go v1.55.0 writes it (Msg.headerSize): its
// version line, each header's name, value and framing, and the blank line that ends it.
func headerBlock(header nats.Header) int {
	n := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, v := range values {
			n += len(name) + len(": ") + len(v) + len("\r\n")
		}
	}
	return n
}

// check answers d's identity, or why no message holds d and gives it back whole.
func (d *Delivery) check(prepare bool) (Identity, error) {
	identity, err := d.Identity()
	if err != nil {
		return Identity{}, err
	}
	switch {
	case !subjectToken(d.Attempt) || len(d.Attempt) > bodies.MaxAttemptID:
		return Identity{}, fmt.Errorf("the attempt id %q is not a subject token of 1 to 22 bytes", d.Attempt)
	case d.Received.IsZero():
		return Identity{}, errors.New("the delivery has no received time")
	case d.Size != int64(len(d.Body)):
		return Identity{}, fmt.Errorf("the size %d is not the body's %d bytes", d.Size, len(d.Body))
	case !HeaderKeeps(d.Hook):
		return Identity{}, fmt.Errorf("the hook %q is no value a header keeps as it is", d.Hook)
	case !HeaderKeeps(d.TargetType):
		return Identity{}, fmt.Errorf("the target type %q is no value a header keeps as it is", d.TargetType)
	case !HeaderKeeps(d.Event):
		return Identity{}, fmt.Errorf("the event %q is no value a header keeps as it is", d.Event)
	}
	if d.Size <= InlineLimit {
		if d.Object != "" {
			return Identity{}, fmt.Errorf("a body of %d bytes is inline, and names no object, not %q", d.Size, d.Object)
		}
		return identity, nil
	}
	want := ObjectName(identity, d.Attempt)
	if prepare && d.Object == "" {
		d.Object = want
	}
	if d.Object == want {
		return identity, nil
	}
	parts := strings.Split(d.Object, ".")
	if len(parts) != 4 {
		return Identity{}, errors.New("the object name has no route, receipt token, digest and attempt")
	}
	if !ValidToken(d.Route, parts[1]) {
		return Identity{}, errors.New("the object's token is not a valid 32-byte receipt token for its route")
	}
	if !isDigest(parts[2]) {
		return Identity{}, errors.New("the object's digest is not 64 bytes of lowercase hex")
	}
	if !subjectToken(parts[3]) || len(parts[3]) > bodies.MaxAttemptID {
		return Identity{}, errors.New("the object's attempt is not a subject token of 1 to 22 bytes")
	}
	return Identity{}, fmt.Errorf("a body of %d bytes is the object %q of its attempt, not %q", d.Size, want, d.Object)
}

// subjectToken reports whether s is one subject token: not empty, and of printable ASCII but for
// the separator and the wildcards.
func subjectToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == '.' || c == '*' || c == '>' {
			return false
		}
	}
	return true
}

// isDigest reports whether s is a sha256 in lowercase hex.
func isDigest(s string) bool { return len(s) == 2*sha256.Size && lowerHex(s) }

// lowerHex reports whether s is of lowercase hex digits alone.
func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// HeaderKeeps reports whether a header carries v as it is: nats.go trims a header value's
// white space and turns each line break into a space (nats.go v1.55.0 writeHeaderValue).
func HeaderKeeps(v string) bool {
	return v == textproto.TrimString(v) && !strings.ContainsAny(v, "\r\n")
}

// ErrHeaderBlock is Message's refusal of a delivery whose headers take more than the header block
// nats-server stores.
var ErrHeaderBlock = errors.New("the header block is too large")

// ErrMessageTooLarge is Message's refusal of a delivery whose message takes more than
// LargestMessage.
var ErrMessageTooLarge = errors.New("the message is too large")

// Read is the delivery msg stores, with its body read back whole from bodies where it is an
// object; an inline body shares msg's Data. A message that is no delivery a receiver stored, or
// whose body is not the one its digest and its size name, is refused with ErrUnreadable. When
// reading the object fails, Read returns the validated delivery metadata without Body beside err.
func Read(ctx context.Context, msg *nats.Msg, bodies nats.ObjectStore) (Delivery, error) {
	d, identity, rest, err := parse(msg)
	if err != nil {
		return Delivery{}, fmt.Errorf("%w: the message on %s: %w", ErrUnreadable, msg.Subject, err)
	}
	digest, _ := hex.DecodeString(d.Digest)
	if d.Object == "" {
		if sum := sha256.Sum256(rest); int64(len(rest)) != d.Size || !bytes.Equal(sum[:], digest) {
			return Delivery{}, fmt.Errorf("%w: the message on %s holds %d bytes inline that are not the body of %d bytes its digest names", ErrUnreadable, msg.Subject, len(rest), d.Size)
		}
		d.Body = rest
		return d, nil
	}
	if len(rest) != 0 {
		return Delivery{}, fmt.Errorf("%w: the message on %s names the object %s and holds %d bytes inline", ErrUnreadable, msg.Subject, d.Object, len(rest))
	}
	if want := ObjectName(identity, d.Attempt); d.Object != want {
		return Delivery{}, fmt.Errorf("%w: the message on %s names the object %s, not its attempt's %s", ErrUnreadable, msg.Subject, d.Object, want)
	}
	if d.Body, err = readObject(ctx, bodies, d.Object, d.Size, digest); err != nil {
		return d, err
	}
	return d, nil
}

// parse validates the receipt identity, headers and framing without reading an object body.
func parse(msg *nats.Msg) (Delivery, Identity, []byte, error) {
	block := headerBlock(msg.Header)
	switch {
	case block > math.MaxUint16:
		return Delivery{}, Identity{}, nil, errors.New("its headers exceed the stored header block cap")
	case block+len(msg.Data) > LargestMessage:
		return Delivery{}, Identity{}, nil, errors.New("its message exceeds the stored message cap")
	}
	for _, name := range []string{hookHeader, targetTypeHeader, eventHeader} {
		if !HeaderKeeps(msg.Header.Get(name)) {
			return Delivery{}, Identity{}, nil, fmt.Errorf("its %s header would not read back whole", name)
		}
	}
	route, token, attempt, err := parseSubject(msg.Subject)
	if err != nil {
		return Delivery{}, Identity{}, nil, err
	}
	senderID, rest, ok := parseContent(msg.Data)
	if !ok {
		return Delivery{}, Identity{}, nil, errors.New("its content holds no sender's id")
	}
	d := Delivery{
		Route:      route,
		Attempt:    attempt,
		Hook:       msg.Header.Get(hookHeader),
		TargetType: msg.Header.Get(targetTypeHeader),
		Event:      msg.Header.Get(eventHeader),
		SenderID:   senderID,
		Digest:     msg.Header.Get(digestHeader),
		Object:     msg.Header.Get(objectHeader),
	}
	if apps, present := msg.Header[targetAppIDHeader]; present {
		if len(apps) != 1 || apps[0] == "" {
			return Delivery{}, Identity{}, nil, errors.New("its target App ID header must hold exactly one nonempty value")
		}
		d.TargetAppID = apps[0]
	}
	identity, err := d.Identity()
	if err != nil {
		return Delivery{}, Identity{}, nil, err
	}
	if identity.Token() != token {
		return Delivery{}, Identity{}, nil, errors.New("its subject's token does not match its receipt identity")
	}
	if id := msg.Header.Get(nats.MsgIdHdr); id != MessageID(identity) {
		return Delivery{}, Identity{}, nil, fmt.Errorf("its message id %q is not its route's and its receipt token's", id)
	}
	received, err := time.Parse(time.RFC3339Nano, msg.Header.Get(receivedHeader))
	if err != nil {
		return Delivery{}, Identity{}, nil, fmt.Errorf("its received time: %w", err)
	}
	size, err := strconv.ParseInt(msg.Header.Get(sizeHeader), 10, 64)
	if err != nil || size < 0 {
		return Delivery{}, Identity{}, nil, fmt.Errorf("its size %q is no count of bytes", msg.Header.Get(sizeHeader))
	}
	if (d.Object == "") != (size <= InlineLimit) {
		return Delivery{}, Identity{}, nil, fmt.Errorf("a body of %d bytes with the object %q, where a body above %d bytes alone is an object", size, d.Object, InlineLimit)
	}
	d.Received, d.Size = received.UTC(), size
	return d, identity, rest, nil
}

// parseSubject is the route, the receipt token and the attempt of a delivery's subject.
func parseSubject(s string) (route Route, token, attempt string, err error) {
	rest, ok := strings.CutPrefix(s, bus.IntakeDeliverySubjects+".")
	if !ok {
		return "", "", "", errors.New("its subject is no stored delivery's")
	}
	routeToken, rest, ok := strings.Cut(rest, ".")
	if !ok || !slices.Contains(Routes(), Route(routeToken)) {
		return "", "", "", errors.New("its route is not github or slack")
	}
	token, attempt, ok = strings.Cut(rest, ".")
	if !ok || !ValidToken(Route(routeToken), token) {
		return "", "", "", errors.New("its token is not a valid 32-byte receipt token for its route")
	}
	if !subjectToken(attempt) || len(attempt) > bodies.MaxAttemptID {
		return "", "", "", errors.New("its attempt is not a subject token of 1 to 22 bytes")
	}
	return Route(routeToken), token, attempt, nil
}

// parseContent is the sender's id a delivery's content holds after its length and a colon, and
// the content past it.
func parseContent(data []byte) (senderID string, rest []byte, ok bool) {
	colon := bytes.IndexByte(data, ':')
	// A length of more digits than an int's could not be the length of data's tail.
	if colon <= 0 || colon > 9 {
		return "", nil, false
	}
	n := 0
	for _, c := range data[:colon] {
		if c < '0' || c > '9' {
			return "", nil, false
		}
		n = 10*n + int(c-'0')
	}
	tail := data[colon+1:]
	if n > len(tail) {
		return "", nil, false
	}
	return string(tail[:n]), tail[n:], true
}

// readObject reads the body of size bytes and sha256 digest that the object name of bodies holds,
// whole: nats.go checks the bytes it reads against the object's own digest at the read's end, and
// the object's digest and size are read against the delivery's before.
func readObject(ctx context.Context, bodies nats.ObjectStore, name string, size int64, digest []byte) ([]byte, error) {
	if bodies == nil {
		return nil, fmt.Errorf("intake delivery: no body store to read the object %s from", name)
	}
	result, err := bodies.Get(name, nats.Context(ctx))
	eventline.APIError("readObject", "STREAM.MSG.GET", err)
	if err != nil {
		return nil, fmt.Errorf("intake delivery: read the object %s: %w", name, err)
	}
	defer result.Close()
	info, err := result.Info()
	if err != nil {
		return nil, fmt.Errorf("intake delivery: read the object %s: %w", name, err)
	}
	if held, err := nats.DecodeObjectDigest(info.Digest); err != nil || info.Size != uint64(size) || !bytes.Equal(held, digest) {
		return nil, fmt.Errorf("%w: the object %s of %d bytes and digest %s is not the body of %d bytes its delivery's digest names", ErrUnreadable, name, info.Size, info.Digest, size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(result, body); err != nil {
		return nil, fmt.Errorf("intake delivery: read the object %s: %w", name, err)
	}
	var past [1]byte
	if n, err := result.Read(past[:]); n != 0 || !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: the object %s is not the body of %d bytes its digest names: %w", ErrUnreadable, name, size, err)
	}
	return body, nil
}
