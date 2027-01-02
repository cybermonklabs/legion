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
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/verify"
)

type Route struct {
	Path  string
	Route delivery.Route
}

const slackWebhookPath = "/webhook/slack"

func Routes() []Route {
	return []Route{
		{Path: "/webhook/github", Route: delivery.GitHub},
		{Path: slackWebhookPath, Route: delivery.Slack},
	}
}

type Reason string

const (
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
	return []Reason{StoreTimeout, StoreError, NoRoom, BadSignature, BadRequest, TooLarge, Method, HeadersTooLarge, Malformed}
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

type Config struct {
	GitHubSecret  string
	SlackSecret   string
	CI, Other     queue.Queue
	BodyBudget    int64
	RoomWait      time.Duration
	GitHubBound   time.Duration
	SlackBound    time.Duration
	Clock         clock.Clock
	Logger        *slog.Logger
	PublishLogger *slog.Logger
	Metrics       *metrics.Registry
}

// Receiver verifies webhooks and acknowledges deliveries after a confirmed write.
type Receiver struct {
	config               Config
	github, slack        *bodybudget.Partition
	deliveries, refusals *metrics.Counter
	answers              *metrics.Histogram
	publishMu            sync.Mutex
	publishClosed        bool
	publishers           sync.WaitGroup
}

func New(config Config) (*Receiver, error) {
	if config.CI == nil || config.Other == nil {
		return nil, errors.New("intake receiver: both intake queues are required")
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
		config.GitHubBound = 6500 * time.Millisecond
	}
	if config.SlackBound == 0 {
		config.SlackBound = time.Second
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
		// arch: receives id=github-intake at="Webhook intake receiver" from="GitHub" via="HTTP or HTTPS" crosses="Signed GitHub App delivery bodies and delivery acknowledgements" direction="two-way"
		// arch: receives id=slack-intake at="Webhook intake receiver" from="Slack" via="HTTPS to the public endpoint, HTTP at the receiver" crosses="Slack event callbacks, challenge, and delivery acknowledgement" direction="two-way"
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
		var admission *bodybudget.AdmissionError
		var timed net.Error
		waitedForRoom := errors.As(err, &admission)
		switch {
		case errors.As(err, &tooLarge):
			refuse(TooLarge, err)
		case waitedForRoom && (errors.Is(err, bodybudget.ErrNoRoom) ||
			route == delivery.Slack && errors.Is(err, context.DeadlineExceeded)):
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
		sender, hook = request.Header.Get("X-GitHub-Delivery"), request.Header.Get("X-GitHub-Hook-ID")
		kind, action = request.Header.Get("X-GitHub-Event"), githubAction(body)
	} else if !verify.Slack(r.config.SlackSecret, body, request.Header.Get("X-Slack-Request-Timestamp"), request.Header.Get("X-Slack-Signature"), r.config.Clock.Now()) {
		refuse(BadSignature, nil)
		return
	} else {
		hook = ""
	}
	signed, size = true, len(body)
	if route == delivery.Slack {
		var payload map[string]json.RawMessage
		err := json.Unmarshal(body, &payload)
		kind = slackKind(payload)
		if err != nil || payload == nil {
			sender = bodyToken(body)
			refuse(BadRequest, errors.New("the signed Slack body is not a JSON object"))
			return
		}
		if stringField(payload, "type") == "url_verification" {
			if ctx.Err() != nil || r.config.Clock.Now().Sub(start) >= bound {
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
	d := delivery.Stored{Route: route, Header: request.Header.Clone(), Body: body, Received: start}
	if sender == "" {
		sender = bodyToken(body)
	}
	lane := delivery.LaneOf(route, kind)
	out := r.config.Other
	if lane == delivery.LaneCI {
		out = r.config.CI
	}
	if ctx.Err() != nil || r.config.Clock.Now().Sub(start) >= bound {
		refuse(StoreTimeout, ctx.Err())
		return
	}
	if !r.beginPublish() {
		refuse(StoreTimeout, http.ErrServerClosed)
		return
	}
	stored := make(chan error, 1)
	answered := make(chan struct{})
	defer close(answered)
	owned = false
	go func() {
		defer r.publishers.Done()
		err, failures := r.put(ctx, out, d.Message())
		release()
		stored <- err
		if len(failures) > 0 {
			<-answered
			r.logPublishFailures(lane, delivery.LogID(sender), failures)
		}
	}()
	select {
	case err = <-stored:
	case <-ctx.Done():
		refuse(StoreTimeout, ctx.Err())
		return
	}
	switch {
	case errors.Is(err, queue.ErrTooLarge):
		refuse(TooLarge, queue.ErrTooLarge)
		return
	case err != nil:
		refuse(StoreTimeout, err)
		return
	case ctx.Err() != nil || r.config.Clock.Now().Sub(start) >= bound:
		refuse(StoreTimeout, ctx.Err())
		return
	}
	r.count(route, hook, "stored")
	webhook(eventline.WebhookStored)
	attrs := []slog.Attr{slog.String("sender_id", sender), slog.String("outcome", "stored")}
	if route == delivery.GitHub {
		attrs = append(attrs, slog.String("X-GitHub-Hook-ID", hook),
			slog.String("X-GitHub-Hook-Installation-Target-Type", d.Header.Get("X-GitHub-Hook-Installation-Target-Type")),
			slog.String("X-GitHub-Hook-Installation-Target-ID", d.Header.Get("X-GitHub-Hook-Installation-Target-ID")))
	}
	logAnswer(r.config.Logger, slog.LevelInfo, "intake stored", attrs...)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (r *Receiver) beginPublish() bool {
	r.publishMu.Lock()
	defer r.publishMu.Unlock()
	if r.publishClosed {
		return false
	}
	r.publishers.Add(1)
	return true
}

// WaitForPublishDiagnostics stops new publishes and waits for outstanding publishers to offer their diagnostics.
// Call it after the HTTP server has stopped.
func (r *Receiver) WaitForPublishDiagnostics(ctx context.Context) {
	r.publishMu.Lock()
	r.publishClosed = true
	r.publishMu.Unlock()

	done := make(chan struct{})
	go func() {
		r.publishers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func bodyToken(body []byte) string {
	sum := sha256.Sum256(body)
	return "body" + hex.EncodeToString(sum[:14])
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

func githubAction(body []byte) string {
	var payload struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(body, &payload)
	return payload.Action
}

func slackKind(payload map[string]json.RawMessage) string {
	var event map[string]json.RawMessage
	_ = json.Unmarshal(payload["event"], &event)
	return eventline.SlackKind(stringField(event, "type"))
}

func (r *Receiver) put(ctx context.Context, out queue.Queue, msg delivery.Message) (error, []string) {
	var err error
	var failures []string
	mayBeStored := false
	const replyRoom = 200 * time.Millisecond
	const maxDefiniteAttempts = 18
	backoff := 50 * time.Millisecond
	deadline, bounded := ctx.Deadline()
	for attempt := 1; ctx.Err() == nil; attempt++ {
		if err != nil && !mayBeStored && bounded && deadline.Sub(r.config.Clock.Now()) < replyRoom {
			return err, failures
		}
		// arch: sends id=receiver-cloud-webhook-queue in="Webhook intake receiver" to="Cloud queues" via="Google Pub/Sub over gRPC or Amazon SQS over HTTPS" crosses="Verified GitHub and Slack webhook deliveries"
		err = out.Put(ctx, msg)
		if failure, ok := err.(*queue.UnconfirmedPubSubPublish); ok {
			failures = append(failures, failure.GRPCStatus)
		}
		if err == nil || errors.Is(err, queue.ErrTooLarge) {
			return err, failures
		}
		mayBeStored = mayBeStored || !queue.DefinitelyNotStored(err)
		if !mayBeStored && attempt == maxDefiniteAttempts {
			return err, failures
		}
		delay := backoff
		if !mayBeStored && bounded {
			// Keep a definite refusal if another publish would start too late to hear its answer.
			room := deadline.Sub(r.config.Clock.Now()) - replyRoom
			if room <= 0 {
				return err, failures
			}
			if delay >= room {
				delay = max(time.Nanosecond, room/2)
			}
		}
		if pauseErr := r.config.Clock.Sleep(ctx, delay); pauseErr != nil {
			return pauseErr, failures
		}
		backoff = min(2*backoff, 500*time.Millisecond)
	}
	return ctx.Err(), failures
}

func (r *Receiver) logPublishFailures(lane delivery.Lane, id string, failures []string) {
	if r.config.PublishLogger == nil {
		return
	}
	for _, status := range failures {
		attrs := []slog.Attr{slog.String("delivery_id", id), slog.String("lane", string(lane))}
		if status != "" {
			attrs = append(attrs, slog.String("grpc_status", status))
		}
		r.config.PublishLogger.LogAttrs(context.Background(), slog.LevelWarn, "intake Pub/Sub publish unconfirmed", attrs...)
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
	}
	if status == http.StatusServiceUnavailable && (route == delivery.Slack || reason == NoRoom) {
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
	attrs := []slog.Attr{slog.String("sender_id", sender), slog.String("route", string(route)),
		slog.String("hook", hook), slog.String("reason", string(reason)), slog.Any("error", err)}
	logAnswer(r.config.Logger, slog.LevelWarn, RefusedLine, attrs...)
}

func logAnswer(logger *slog.Logger, level slog.Level, message string, attrs ...slog.Attr) {
	if !logger.Enabled(context.Background(), level) {
		return
	}
	record := slog.NewRecord(time.Now(), level, message, 0)
	record.AddAttrs(attrs...)
	eventline.Hand(logger.Handler(), record)
}
