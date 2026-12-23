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

type Route struct {
	Path  string
	Route delivery.Route
}

func Routes() []Route {
	return []Route{
		{Path: "/webhook/github", Route: delivery.GitHub},
		{Path: "/webhook/slack", Route: delivery.Slack},
	}
}

type Reason string

const (
	FullStore       Reason = "full_store"
	StoreTimeout    Reason = "store_timeout"
	StoreError      Reason = "store_error"
	NoRoom          Reason = "no_room"
	BadSignature    Reason = "bad_signature"
	BadRequest      Reason = "bad_request"
	TooLarge        Reason = "too_large"
	Method          Reason = "method"
	HeadersTooLarge Reason = "headers_too_large"
	Malformed       Reason = "malformed"
)

const NoRoute delivery.Route = "none"

func Reasons() []Reason {
	return []Reason{FullStore, StoreTimeout, StoreError, NoRoom, BadSignature, BadRequest, TooLarge, Method, HeadersTooLarge, Malformed}
}

const loggedUnverified = 128

func unverifiedSender(id string) string { return id[:min(len(id), loggedUnverified)] }

const (
	DeliveriesMetric    = "envoy_intake_deliveries_total"
	RefusalsMetric      = "envoy_intake_refusals_total"
	AnswerSecondsMetric = "envoy_intake_answer_seconds"
)

const (
	RefusedLine   = "intake refused"
	StartedLine   = "intake receiver started"
	HeartbeatLine = "intake receiver heartbeat"
	StoppedLine   = "intake receiver stopped"
)

const UnverifiedHook = "unverified"

var ErrStoreFull = errors.New("intake receiver: the store is full")

var ErrRefused = errors.New("intake receiver: the store refused the write")

type Store interface {
	PutBody(ctx context.Context, name string, body []byte) error
	DeleteBody(ctx context.Context, name string) error
	Publish(ctx context.Context, msg *nats.Msg) (duplicate bool, err error)
}

type Config struct {
	GitHubSecret string
	SlackSecret  string
	Store        Store
	BodyBudget   int64
	RoomWait     time.Duration
	GitHubBound  time.Duration
	SlackBound   time.Duration
	Clock        clock.Clock
	Logger       *slog.Logger
	Metrics      *metrics.Registry
}

type Receiver struct {
	config               Config
	github, slack        *bodybudget.Partition
	deliveries, refusals *metrics.Counter
	answers              *metrics.Histogram
}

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
		var payload map[string]json.RawMessage
		err := json.Unmarshal(body, &payload)
		kind = slackKind(payload)
		if err != nil || payload == nil {
			identity, _ := (delivery.Delivery{Route: route, Digest: digest}).Identity()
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
	if !delivery.HeaderKeeps(event) {
		event = ""
	}
	d := delivery.Delivery{Route: route, Attempt: nuid.Next(), SenderID: sender, Hook: hook,
		Event: event, Received: start, Digest: digest, Size: int64(len(body)), Body: body}
	var targetAppID string
	if route == delivery.GitHub {
		d.TargetType = request.Header.Get("X-GitHub-Hook-Installation-Target-Type")
		targetAppID = request.Header.Get("X-GitHub-Hook-Installation-Target-ID")
		d.SetTargetAppID(targetAppID)
	}
	if sender == "" {
		identity, err := d.Identity()
		if err != nil {
			refuse(StoreError, err)
			return
		}
		sender = identity.Token()
	}
	msg, err := d.PrepareMessage()
	if errors.Is(err, delivery.ErrHeaderBlock) && d.Event != "" && d.TargetAppID == "" {
		d.Event = ""
		msg, err = d.Message()
	}
	if err != nil {
		refuse(StoreError, err)
		return
	}
	if d.Object == "" {
		body, d.Body = nil, nil
	}
	if ctx.Err() != nil {
		refuse(StoreTimeout, ctx.Err())
		return
	}
	type result struct {
		duplicate  bool
		err        error
		unanswered bool
	}
	stored := make(chan result, 1)
	owned = false
	go func() {
		defer release()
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
			"X-GitHub-Hook-ID", hook,
			"X-GitHub-Hook-Installation-Target-Type", d.TargetType,
			"X-GitHub-Hook-Installation-Target-ID", targetAppID)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func stringField(payload map[string]json.RawMessage, key string) string {
	raw := payload[key]
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var value string
	_ = json.Unmarshal(raw, &value)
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

// slackKind is the kind contracts.SlackKindOf names a Slack payload by, from its event's type,
// which this decode keeps alone, so no other object of the event is decoded.
func slackKind(payload map[string]json.RawMessage) string {
	var event struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(payload["event"], &event)
	return contracts.SlackKindOf(event.Type)
}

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

func (r *Receiver) RefusedByServer(route delivery.Route, status int) {
	reason, err := serverRefusal(status)
	r.record(route, "", UnverifiedHook, reason, err)
}

func serverRefusal(status int) (Reason, error) {
	if status == http.StatusRequestHeaderFieldsTooLarge {
		return HeadersTooLarge, fmt.Errorf("net/http refused its request line and headers: above %d bytes or 500 values", maxRequestHeaderBytes)
	}
	return Malformed, fmt.Errorf("net/http answered %d %s before any handler ran", status, http.StatusText(status))
}

func (r *Receiver) record(route delivery.Route, sender, hook string, reason Reason, err error) {
	r.count(route, hook, "refused")
	r.refusals.Inc([2]string{"route", string(route)}, [2]string{"hook", hook}, [2]string{"reason", string(reason)})
	r.config.Logger.Warn(RefusedLine, "sender_id", sender, "route", route, "hook", hook, "reason", reason, "error", err)
}
