// Package receiver is webhook intake's public receiver (R1, R4, R5 and R6 of
// dispatch://INFRA-8421): it serves POST /webhook/github and POST /webhook/slack from one route
// table, checks each signature on the raw bytes before it parses anything, stores the delivery and
// answers 2xx only once the delivery stream has acknowledged it, within 7 seconds of the request's
// first byte (2 for Slack). It counts each delivery by route, hook and outcome and each refusal by
// route, hook and reason, and writes one "intake refused" line for each refusal. It holds the two
// webhook secrets alone: its settings are a closed list, and it refuses to start beside a setting
// of another Envoy or Dispatch program, a GitHub credential or a private-name term list.
package receiver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the receiver is built.
var errNotBuilt = errors.New("intake receiver: not built")

// Route is one route of the receiver's table: the path it serves and the route its deliveries
// are stored under.
type Route struct {
	Path  string
	Route delivery.Route
}

// Routes is the receiver's route table, which its handler serves and every test of a route walks.
func Routes() []Route {
	return []Route{
		{Path: "/webhook/github", Route: delivery.GitHub},
		{Path: "/webhook/slack", Route: delivery.Slack},
	}
}

// Reason is why the receiver answered a request other than 2xx.
type Reason string

// The reasons of R6.
const (
	// FullStore is a 503: the delivery stream or the body store is full.
	FullStore Reason = "full_store"
	// StoreTimeout is a 503: the store did not acknowledge within the request's bound.
	StoreTimeout Reason = "store_timeout"
	// StoreError is a 503: the store answered an error.
	StoreError Reason = "store_error"
	// NoRoom is a 503 with Retry-After: 1: the body budget had no room for the body.
	NoRoom Reason = "no_room"
	// BadSignature is a 401: a bad or absent signature.
	BadSignature Reason = "bad_signature"
	// TooLarge is a 413: a body above 25 MiB from GitHub or 1 MiB from Slack.
	TooLarge Reason = "too_large"
	// Method is a 405 with Allow: POST: any method but POST.
	Method Reason = "method"
)

// Reasons is every reason the receiver refuses for, which every test of a refusal walks.
func Reasons() []Reason {
	return []Reason{FullStore, StoreTimeout, StoreError, NoRoom, BadSignature, TooLarge, Method}
}

// The receiver's metrics (the spec's "Names a reader needs").
const (
	// DeliveriesMetric counts each delivery by route, hook and outcome: stored, duplicate or
	// refused.
	DeliveriesMetric = "envoy_intake_deliveries_total"
	// RefusalsMetric counts each refusal by route, hook and reason.
	RefusalsMetric = "envoy_intake_refusals_total"
	// AnswerSecondsMetric is the histogram of the answer time by route, from the request's
	// first byte to its answer.
	AnswerSecondsMetric = "envoy_intake_answer_seconds"
)

// The receiver's log lines, each one JSON line.
const (
	// RefusedLine is written once for each refusal, with the sender's id, the route, the hook,
	// the reason and the time.
	RefusedLine = "intake refused"
	// StartedLine, HeartbeatLine and StoppedLine are written when a receiver starts to listen,
	// every 5 seconds after, and when it stops.
	StartedLine   = "intake receiver started"
	HeartbeatLine = "intake receiver heartbeat"
	StoppedLine   = "intake receiver stopped"
)

// UnverifiedHook is the hook label of a request whose signature does not check, so no unsigned
// request adds a label value.
const UnverifiedHook = "unverified"

// ErrStoreFull is the error a Store answers when the delivery stream or the body store refuses
// a write for want of room.
var ErrStoreFull = errors.New("intake receiver: the store is full")

// Store is where the receiver stores a delivery. An error that is ErrStoreFull is a full store,
// one that is context.DeadlineExceeded a timeout, and any other a store's error.
type Store interface {
	// PutBody puts body as the object name of the body store, and returns once the store has
	// acknowledged it whole.
	PutBody(ctx context.Context, name string, body []byte) error
	// DeleteBody deletes the object name of the body store.
	DeleteBody(ctx context.Context, name string) error
	// Publish stores msg in the delivery stream, and reports whether the stream answered it a
	// duplicate of a delivery stored within its window.
	Publish(ctx context.Context, msg *nats.Msg) (duplicate bool, err error)
}

// NATSStore is the Store of the delivery stream and the body store js reaches.
func NATSStore(js nats.JetStreamContext) (Store, error) { return nil, errNotBuilt }

// Config is one receiver.
type Config struct {
	// GitHubSecret and SlackSecret are the two webhook secrets.
	GitHubSecret string
	SlackSecret  string
	// Store is where deliveries are stored (NATSStore in production).
	Store Store
	// BodyBudget bounds the bodies not yet stored in memory, Slack's room apart from GitHub's in
	// it; zero is 64 MiB. RoomWait is how long a body waits for room before its 503.
	BodyBudget int64
	RoomWait   time.Duration
	// GitHubBound and SlackBound are how long after a request's first byte its body must be
	// read and its delivery stored, or the answer is 503; zero is 7 seconds and 2 seconds.
	GitHubBound time.Duration
	SlackBound  time.Duration
	// Clock stamps each delivery's received time and Slack's signature window.
	Clock clock.Clock
	// Logger takes the receiver's lines and Metrics its metrics.
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Receiver is one running receiver.
type Receiver struct{}

// New is the receiver config describes.
func New(config Config) (*Receiver, error) { return nil, errNotBuilt }

// Handler serves the route table.
func (r *Receiver) Handler() http.Handler { return http.NotFoundHandler() }
