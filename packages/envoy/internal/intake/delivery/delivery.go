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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/serverheader"
	"github.com/sjawhar/envoy/topology"
)

var ErrUnreadable = errors.New("intake delivery: not a stored delivery")

type Route string

const (
	GitHub Route = topology.IntakeGitHubRoute
	Slack  Route = topology.IntakeSlackRoute
)

func Routes() []Route { return []Route{GitHub, Slack} }

type Identity struct {
	route  Route
	token  string
	digest string
}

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

func (identity Identity) Route() Route { return identity.route }

func (identity Identity) Token() string { return identity.token }

const tokenLength = 32

func ValidToken(route Route, token string) bool {
	if !slices.Contains(Routes(), route) || len(token) != tokenLength {
		return false
	}
	return lowerHex(token) ||
		((route == Slack && token[:4] == "body" || route == GitHub && token[:4] == statusPrefix) && lowerHex(token[4:]))
}

func Subject(identity Identity, attempt string) string {
	return bus.IntakeDeliverySubjects + "." + string(identity.route) + "." + identity.token + "." + attempt
}

func Filter(route Route) string {
	return bus.IntakeDeliverySubjects + "." + string(route) + ".>"
}

func MessageID(identity Identity) string { return string(identity.route) + "." + identity.token }

func Durable(route Route) string {
	if route == Slack {
		return bus.IntakeSlackDurable
	}
	return bus.IntakeGitHubDurable
}

func HookLabel(hookID string) string { return hookID }

const InlineLimit = topology.IntakeInlineLimit

const LargestMessage = topology.IntakeLargestMessage

type Delivery struct {
	Route       Route
	Attempt     string
	Hook        string
	TargetType  string
	TargetAppID string
	Event       string
	SenderID    string
	Received    time.Time
	Digest      string
	Size        int64
	Object      string
	Body        []byte
}

func ObjectName(identity Identity, attempt string) string {
	return string(identity.route) + "." + identity.token + "." + identity.digest + "." + attempt
}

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

func (d Delivery) Message() (*nats.Msg, error) {
	return d.message(false)
}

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

func headerBlock(header nats.Header) int {
	n := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, v := range values {
			n += len(name) + len(": ") + len(v) + len("\r\n")
		}
	}
	return n
}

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
	}
	for _, field := range [...]struct{ name, value string }{{"hook", d.Hook}, {"target type", d.TargetType}, {"event", d.Event}} {
		if err := HeaderRefusal(field.value); err != nil {
			return Identity{}, fmt.Errorf("the %s %q: %w", field.name, field.value, err)
		}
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

func isDigest(s string) bool { return len(s) == 2*sha256.Size && lowerHex(s) }

func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

var errNotKept = errors.New("a header does not keep the value as it is")

// HeaderRefusal answers why a new delivery's header may not hold v, or nil where it may: v does not read
// back as it was written, or holds the name of a header that the NATS server acts on, which is a
// serverheader.ErrNamed. Read takes a stored delivery whose header holds such a name.
func HeaderRefusal(v string) error {
	switch {
	case !readsBack(v):
		return errNotKept
	case serverheader.Named(v):
		return serverheader.ErrNamed
	}
	return nil
}

func readsBack(v string) bool { return v == textproto.TrimString(v) && !strings.ContainsAny(v, "\r\n") }

var ErrHeaderBlock = errors.New("the header block is too large")

var ErrMessageTooLarge = errors.New("the message is too large")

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

func parse(msg *nats.Msg) (Delivery, Identity, []byte, error) {
	block := headerBlock(msg.Header)
	switch {
	case block > math.MaxUint16:
		return Delivery{}, Identity{}, nil, errors.New("its headers exceed the stored header block cap")
	case block+len(msg.Data) > LargestMessage:
		return Delivery{}, Identity{}, nil, errors.New("its message exceeds the stored message cap")
	}
	for _, name := range []string{hookHeader, targetTypeHeader, eventHeader} {
		if !readsBack(msg.Header.Get(name)) {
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

func parseContent(data []byte) (senderID string, rest []byte, ok bool) {
	colon := bytes.IndexByte(data, ':')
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

func readObject(ctx context.Context, bodies nats.ObjectStore, name string, size int64, digest []byte) ([]byte, error) {
	if bodies == nil {
		return nil, fmt.Errorf("intake delivery: no body store to read the object %s from", name)
	}
	result, err := bodies.Get(name, nats.Context(ctx))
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
