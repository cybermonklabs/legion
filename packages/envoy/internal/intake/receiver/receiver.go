// Package receiver verifies and durably stores GitHub and Slack webhook deliveries.
package receiver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/verify"
)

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

// The reasons a request is refused.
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
	// BadRequest is a 400: a signed Slack body is not a JSON object.
	BadRequest Reason = "bad_request"
	// TooLarge is a 413: a body above 25 MiB from GitHub or 1 MiB from Slack.
	TooLarge Reason = "too_large"
	// Method is a 405 with Allow: POST: any method but POST.
	Method Reason = "method"
	// HeadersTooLarge is an HTTP/1 431 from net/http before a handler runs.
	HeadersTooLarge Reason = "headers_too_large"
	// Malformed is another HTTP/1 response net/http writes before a handler runs
	// (400, 417, 501 or 505).
	Malformed Reason = "malformed"
)

// NoRoute is the route label of a refusal whose request line names neither route's path, or whose
// request line the receiver did not read (requestConnection).
const NoRoute delivery.Route = "none"

// Reasons is every reason the receiver refuses for, which every test of a refusal walks.
func Reasons() []Reason {
	return []Reason{FullStore, StoreTimeout, StoreError, NoRoom, BadSignature, BadRequest, TooLarge, Method, HeadersTooLarge, Malformed}
}

// loggedUnverified is the most of an unverified X-GitHub-Delivery a refusal line carries: the
// signature covers no header, and the public server reads up to 48 KiB of them, so a line written
// before the signature checks holds no more than a GitHub delivery id with room to spare.
const loggedUnverified = 128

// unverifiedSender is id as a refusal line before its signature checks carries it.
func unverifiedSender(id string) string { return id[:min(len(id), loggedUnverified)] }

// The receiver's metrics.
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

// ErrRefused is the error a Store answers when the store itself refuses a write for any other
// reason, so the write is known not to be stored.
var ErrRefused = errors.New("intake receiver: the store refused the write")

// Store is where the receiver stores a delivery. An error that is ErrStoreFull or ErrRefused is
// the store's own refusal, or a refusal before anything was sent, and nothing of the write is
// stored. Any other error, a timeout's or a lost connection's, leaves unknown whether it was.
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

// Receiver holds the route table's shared body budget and observations.
type Receiver struct {
	config               Config
	github, slack        *bodybudget.Partition
	deliveries, refusals *metrics.Counter
	answers              *metrics.Histogram
}

// New constructs a receiver. Startup checks of provisioned stores belong to the
// program, before it exposes this handler.
func New(config Config) (*Receiver, error) {
	if config.Store == nil {
		return nil, errors.New("intake receiver: no store")
	}
	if config.BodyBudget < 0 || config.RoomWait < 0 || config.GitHubBound < 0 || config.SlackBound < 0 {
		return nil, errors.New("intake receiver: budgets and waits must be non-negative")
	}
	if config.BodyBudget == 0 {
		config.BodyBudget = bodybudget.DefaultBodyBudget
	}
	if config.RoomWait == 0 {
		config.RoomWait = time.Second
	}
	if config.GitHubBound == 0 {
		config.GitHubBound = 7 * time.Second
	}
	if config.SlackBound == 0 {
		config.SlackBound = 2 * time.Second
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if config.Metrics == nil {
		config.Metrics = metrics.New()
	}
	github, slack := bodybudget.NewPartitioned(config.BodyBudget, min(2<<20, max(1, config.BodyBudget/8)))
	return &Receiver{
		config: config, github: github, slack: slack,
		deliveries: config.Metrics.NewCounter(DeliveriesMetric, "Webhook deliveries by route, hook and outcome."),
		refusals:   config.Metrics.NewCounter(RefusalsMetric, "Refused webhook deliveries by route, hook and reason."),
		answers:    config.Metrics.NewHistogram(AnswerSecondsMetric, "Webhook answer time in seconds.", metrics.DefaultBuckets),
	}, nil
}

// Handler serves each path from Routes, including its method check.
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range Routes() {
		mux.HandleFunc(route.Path, func(w http.ResponseWriter, request *http.Request) {
			r.answer(w, request, route.Route)
		})
	}
	return mux
}

func (r *Receiver) answer(w http.ResponseWriter, request *http.Request, route delivery.Route) {
	start := requestStart(request, r.config.Clock)
	defer func() {
		r.answers.Observe(r.config.Clock.Now().Sub(start).Seconds(), [2]string{"route", string(route)})
	}()
	// Before its signature checks, a GitHub request's sender's id is bounded in its refusal line
	// (unverifiedSender); a signed one's is whole.
	sender, hook := unverifiedSender(request.Header.Get("X-GitHub-Delivery")), UnverifiedHook
	if route == delivery.Slack {
		sender = ""
	}
	// A delivery whose signature checks writes one webhook line, of the result its answer gives
	// it; kind, action and size are its line's, set once the signature checks.
	signed, kind, action, size := false, "", "", 0
	webhook := func(result eventline.WebhookResult) {
		eventline.NewWebhook(eventline.WebhookRoute(route), kind, action, hook, result, size).Write()
	}
	refuse := func(reason Reason, err error) {
		if signed {
			webhook(eventline.WebhookRefused)
		}
		r.refused(w, route, sender, hook, reason, err)
	}
	if request.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		refuse(Method, nil)
		return
	}
	budget, bound, cap := r.github, r.config.GitHubBound, int64(25<<20)
	if route == delivery.Slack {
		budget, bound, cap = r.slack, r.config.SlackBound, 1<<20
	}
	remaining := bound - r.config.Clock.Now().Sub(start)
	ctx, cancel := clock.WithShownTimeout(r.config.Clock, request.Context(), remaining)
	defer cancel()
	// The socket deadline interrupts a stalled network read. Closing the body also
	// interrupts readers such as io.Pipe on an in-process HTTP transport.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(remaining))
	stopRead := context.AfterFunc(ctx, func() { _ = request.Body.Close() })
	body, release, err := budget.Read(ctx, request.Body, request.ContentLength, cap, r.config.RoomWait)
	stopRead()
	if err != nil {
		defer release()
		var tooLarge *http.MaxBytesError
		var timed net.Error
		switch {
		case errors.As(err, &tooLarge):
			refuse(TooLarge, err)
		case errors.Is(err, bodybudget.ErrNoRoom):
			refuse(NoRoom, err)
		case ctx.Err() != nil || (errors.As(err, &timed) && timed.Timeout()):
			refuse(StoreTimeout, err)
		default:
			refuse(StoreError, err)
		}
		return
	}
	owned := true
	defer func() {
		if owned {
			release()
		}
	}()
	// No JSON parser, hook label or sender id from the body precedes verification.
	if route == delivery.GitHub {
		if !verify.Github(r.config.GitHubSecret, body, request.Header.Get("X-Hub-Signature-256")) {
			refuse(BadSignature, nil)
			return
		}
		sender, hook = request.Header.Get("X-GitHub-Delivery"), delivery.HookLabel(request.Header.Get("X-GitHub-Hook-ID"))
		kind, action = request.Header.Get("X-GitHub-Event"), githubAction(body)
	} else if !verify.Slack(r.config.SlackSecret, body, request.Header.Get("X-Slack-Request-Timestamp"), request.Header.Get("X-Slack-Signature"), r.config.Clock.Now()) {
		refuse(BadSignature, nil)
		return
	} else {
		hook = ""
	}
	signed, size = true, len(body)
	event := request.Header.Get("X-GitHub-Event")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if route == delivery.Slack {
		// Validate every value without allocating maps and slices for nested objects.
		var payload map[string]json.RawMessage
		err := json.Unmarshal(body, &payload)
		kind = slackKind(payload)
		if err != nil || payload == nil {
			identity, _ := delivery.NewIdentity(route, "", digest)
			sender = identity.Token()
			refuse(BadRequest, errors.New("the signed Slack body is not a JSON object"))
			return
		}
		event = stringField(payload, "type")
		if event == "url_verification" {
			if ctx.Err() != nil {
				refuse(StoreTimeout, ctx.Err())
				return
			}
			webhook(eventline.WebhookIgnored)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]json.RawMessage{"challenge": payload["challenge"]})
			return
		}
		sender = stringField(payload, "event_id")
	}
	identity, err := delivery.NewIdentity(route, sender, digest)
	if err != nil {
		refuse(StoreError, err)
		return
	}
	d := delivery.Delivery{Route: route, Attempt: nuid.Next(), SenderID: sender, Hook: hook,
		Event: event, Received: start, Digest: digest, Size: int64(len(body)), Body: body}
	if sender == "" {
		sender = identity.Token()
	}
	if route == delivery.GitHub {
		d.TargetType = request.Header.Get("X-GitHub-Hook-Installation-Target-Type")
	}
	if len(body) > delivery.InlineLimit {
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	// R6 keeps the event in a header only where a header carries it whole.
	if !delivery.HeaderKeeps(d.Event) {
		d.Event = ""
	}
	msg, err := d.Message()
	if errors.Is(err, delivery.ErrHeaderBlock) && d.Event != "" {
		d.Event = ""
		msg, err = d.Message()
	}
	if err != nil {
		refuse(StoreError, err)
		return
	}
	if d.Object == "" {
		// Message copied the inline body. Keep its charge until Publish returns,
		// but do not keep the original read buffer alive beside msg.Data.
		body, d.Body = nil, nil
	}
	if ctx.Err() != nil {
		refuse(StoreTimeout, ctx.Err())
		return
	}
	type result struct {
		duplicate bool
		err       error
		// unanswered is an error that is no refusal of the store's own (refused), a timeout or a
		// lost connection, after which the write may still be stored.
		unanswered bool
	}
	stored := make(chan result, 1)
	// The worker owns the body charge until both calls end, even if a faulty store
	// ignores its context. Returning 503 must not free memory a store still reads.
	owned = false
	go func() {
		defer release()
		// A body put or a publish the store refused (refused) stores nothing, so the attempt's
		// object goes, as it does after a duplicate acknowledgement; after any other error the
		// store may hold the write, and the object stays for the processor's reclaim.
		if d.Object != "" {
			if err := r.config.Store.PutBody(ctx, d.Object, body); err != nil {
				if refused(err) && ctx.Err() == nil {
					r.deleteObject(ctx, d.Object)
				}
				stored <- result{err: err, unanswered: !refused(err)}
				return
			}
		}
		duplicate, err := r.config.Store.Publish(ctx, msg)
		unanswered := err != nil && !refused(err)
		if d.Object != "" && ctx.Err() == nil && (duplicate || (err != nil && !unanswered)) {
			r.deleteObject(ctx, d.Object)
		}
		stored <- result{duplicate: duplicate, err: err, unanswered: unanswered}
	}()
	var answer result
	select {
	case answer = <-stored:
	case <-ctx.Done():
		refuse(StoreTimeout, ctx.Err())
		return
	}
	if answer.unanswered || ctx.Err() != nil || r.config.Clock.Now().Sub(start) >= bound {
		refuse(StoreTimeout, answer.err)
		return
	}
	if answer.err != nil {
		if errors.Is(answer.err, ErrStoreFull) {
			refuse(FullStore, answer.err)
		} else {
			refuse(StoreError, answer.err)
		}
		return
	}
	outcome, lineResult := "stored", eventline.WebhookStored
	if answer.duplicate {
		outcome, lineResult = "duplicate", eventline.WebhookDuplicate
	}
	r.count(route, hook, outcome)
	webhook(lineResult)
	if route == delivery.GitHub {
		r.config.Logger.Info("intake stored", "sender_id", sender, "outcome", outcome,
			"X-GitHub-Hook-ID", request.Header.Get("X-GitHub-Hook-ID"),
			"X-GitHub-Hook-Installation-Target-Type", request.Header.Get("X-GitHub-Hook-Installation-Target-Type"),
			"X-GitHub-Hook-Installation-Target-ID", request.Header.Get("X-GitHub-Hook-Installation-Target-ID"))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// stringField reads an exact-case string field; absent, null and other values are empty.
func stringField(payload map[string]json.RawMessage, key string) string {
	raw := payload[key]
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var value string
	_ = json.Unmarshal(raw, &value) // The complete payload has already passed JSON validation.
	return value
}

// githubAction is a GitHub payload's action, empty where the body is no JSON object or its action
// no string. Its decode keeps no other field of a body of up to 25 MiB.
func githubAction(body []byte) string {
	var payload struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(body, &payload)
	return payload.Action
}

// slackKind is the kind contracts.SlackKind names a Slack payload by. SlackKind reads only its
// event's type, which this decode keeps alone, so no other object of the event is decoded.
func slackKind(payload map[string]json.RawMessage) string {
	var event struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(payload["event"], &event)
	return contracts.SlackKind(map[string]any{"event": map[string]any{"type": event.Type}})
}

// refused reports whether err is the store's own refusal of a write (Store).
func refused(err error) bool { return errors.Is(err, ErrStoreFull) || errors.Is(err, ErrRefused) }

func (r *Receiver) deleteObject(ctx context.Context, name string) {
	if err := r.config.Store.DeleteBody(ctx, name); err != nil {
		r.config.Logger.Warn("intake object cleanup failed", "object", name, "error", err)
	}
}

func (r *Receiver) count(route delivery.Route, hook, outcome string) {
	r.deliveries.Inc([2]string{"route", string(route)}, [2]string{"hook", hook}, [2]string{"outcome", outcome})
}

func (r *Receiver) refused(w http.ResponseWriter, route delivery.Route, sender, hook string, reason Reason, err error) {
	r.record(route, sender, hook, reason, err)
	status := http.StatusServiceUnavailable
	switch reason {
	case Method:
		status = http.StatusMethodNotAllowed
	case BadSignature:
		status = http.StatusUnauthorized
	case BadRequest:
		status = http.StatusBadRequest
	case TooLarge:
		status = http.StatusRequestEntityTooLarge
	case NoRoom:
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, "intake refused: "+string(reason), status)
}

// RefusedByServer records an answer of status that net/http writes before any handler runs
// (Server): a refusal like each other, with the hook "unverified", under the route its
// connection's first request line names where the receiver read that line whole, and NoRoute for
// any other path and any other request (requestConnection).
func (r *Receiver) RefusedByServer(route delivery.Route, status int) {
	reason, err := serverRefusal(status)
	r.record(route, "", UnverifiedHook, reason, err)
}

// serverRefusal is the reason and the error of an answer of status that net/http wrote before any
// handler ran: HeadersTooLarge for its 431, and Malformed for any other.
func serverRefusal(status int) (Reason, error) {
	if status == http.StatusRequestHeaderFieldsTooLarge {
		return HeadersTooLarge, fmt.Errorf("net/http refused its request line and headers: above %d bytes or 500 values", maxRequestHeaderBytes)
	}
	return Malformed, fmt.Errorf("net/http answered %d %s before any handler ran", status, http.StatusText(status))
}

// record counts a refusal and writes its line.
func (r *Receiver) record(route delivery.Route, sender, hook string, reason Reason, err error) {
	r.count(route, hook, "refused")
	r.refusals.Inc([2]string{"route", string(route)}, [2]string{"hook", hook}, [2]string{"reason", string(reason)})
	r.config.Logger.Warn(RefusedLine, "sender_id", sender, "route", route, "hook", hook, "reason", reason, "error", err)
}
