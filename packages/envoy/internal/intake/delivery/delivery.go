// Package delivery is a stored delivery of webhook intake: the message one attempt of the
// receiver publishes to ENVOY_INTAKE_DELIVERIES and the processor takes through its route's
// durable (R3, R5 and R7 of dispatch://INFRA-8421). Each attempt is stored under a subject of its
// own (Subject), envoy.intake.deliveries.<route>.<token>.<attempt>, and its message id
// (Nats-Msg-Id) is its route and its sender's token (MessageID), the same for every attempt, so a
// copy within the stream's duplicate window adds no copy. The sender's id itself, X-GitHub-Delivery
// or Slack's event_id, is carried in the stored message's body alone, never in a header, a
// subject, a key or an object name, each of which holds its token (Token). Its body is inline at
// or below InlineLimit, and otherwise an object of envoy_intake_bodies named by its route, its
// sender's token, its digest and the attempt id the receiver made for its request, so two copies
// of one delivery never share an object.
//
// Subject, Filter, Token and MessageID are the one place the subject's and the message id's forms
// are written: every caller and every test names them through these.
package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsgrant"
)

// errNotBuilt is what each call answers until the stored delivery is built.
var errNotBuilt = errors.New("intake delivery: not built")

// Route is the route a delivery came in on.
type Route string

// The two routes the receiver serves.
const (
	GitHub Route = "github"
	Slack  Route = "slack"
)

// Routes is both routes, so a test that walks them covers a route added later.
func Routes() []Route { return []Route{GitHub, Slack} }

// Token is the subject token of a sender's id: the lowercase hex of the first 16 bytes of its
// sha256, so any id GitHub or Slack sends is one token of a fixed length, and every attempt of
// one delivery shares it.
func Token(senderID string) string {
	sum := sha256.Sum256([]byte(senderID))
	return hex.EncodeToString(sum[:16])
}

// Subject is the subject one attempt of the receiver stores a delivery under:
// envoy.intake.deliveries.<route>.<token of the sender's id>.<attempt>.
func Subject(route Route, senderID, attempt string) string {
	return natsgrant.IntakeDeliverySubjects + "." + string(route) + "." + Token(senderID) + "." + attempt
}

// Filter is the subject filter of route's durable: every attempt of every delivery of the route.
func Filter(route Route) string {
	return natsgrant.IntakeDeliverySubjects + "." + string(route) + ".>"
}

// MessageID is the message id (Nats-Msg-Id) every attempt of a delivery of route from senderID is
// stored with: <route>.<token>, so a copy within the stream's duplicate window adds no copy, and
// equal ids on the two routes never meet.
func MessageID(route Route, senderID string) string { return string(route) + "." + Token(senderID) }

// Durable is the name of route's durable on the delivery stream, which Filter filters.
func Durable(route Route) string {
	if route == Slack {
		return natsgrant.IntakeSlackDurable
	}
	return natsgrant.IntakeGitHubDurable
}

// HookLabel is the hook label of a signed GitHub request, from its
// X-GitHub-Hook-Installation-Target-Type and X-GitHub-Hook-ID: the hook the receiver stores with
// the delivery and counts it under, and the processor looks up on its hook list.
func HookLabel(targetType, hookID string) string { return "" }

// InlineLimit is the largest body a stored delivery carries inline; a larger one is an object.
const InlineLimit = 512 << 10

// Delivery is one stored delivery.
type Delivery struct {
	// Route is the route it came in on.
	Route Route
	// Attempt is the id the receiver made for the request that stored it.
	Attempt string
	// Hook is the hook label the receiver gave it: GitHub's
	// X-GitHub-Hook-Installation-Target-Type and X-GitHub-Hook-ID of a signed request.
	Hook string
	// Event is GitHub's X-GitHub-Event, or Slack's event type.
	Event string
	// SenderID is X-GitHub-Delivery or Slack's event_id, which MessageID keys the message on.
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
// route, its sender's token, its digest and the attempt's id.
func ObjectName(route Route, senderID, digest, attempt string) string { return "" }

// Message is the stream message d is stored as: its Subject, its headers, its message id and its
// body, the sender's id within it, with the body inline where it is small.
func (d Delivery) Message() (*nats.Msg, error) { return nil, errNotBuilt }

// Read is the delivery msg stores, with its body read back whole from bodies where it is an
// object.
func Read(ctx context.Context, msg *nats.Msg, bodies nats.ObjectStore) (Delivery, error) {
	return Delivery{}, errNotBuilt
}
