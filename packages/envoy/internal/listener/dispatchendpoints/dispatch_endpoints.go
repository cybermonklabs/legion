// Package dispatchendpoints takes the requests that Dispatch sends on NATS to the listener beside it.
// The answers come from internal/programcalls.
package dispatchendpoints

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// EnvDispatchEndpoints is on or off, and unset is off.
const EnvDispatchEndpoints = "ENVOY_DISPATCH_ENDPOINTS"

const (
	dispatchEndpointRequestsMetric = "envoy_dispatch_endpoint_requests_total"
	dispatchEndpointSecondsMetric  = "envoy_dispatch_endpoint_duration_seconds"
)

const dispatchEndpointsInFlight = 2*contracts.MaxBroadcastRecipients + 56

const dispatchEndpointsRenewInterval = 5 * time.Second

const dispatchEndpointDropped = "dropped"

var dispatchEndpointOutcomes = map[string][]string{
	native.DispatchEndpointInterestsList:     {listenerwire.DispatchOutcomeInterests},
	native.DispatchEndpointInterestsUnfollow: {listenerwire.DispatchOutcomeRemoved},
	native.DispatchEndpointSendsResolve: {
		listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeNoReceiver, listenerwire.DispatchOutcomeStopped,
		listenerwire.DispatchOutcomeHandedOff, listenerwire.DispatchOutcomeUnknown, listenerwire.DispatchOutcomeRefused,
		listenerwire.DispatchOutcomeOutsideProjects, listenerwire.DispatchOutcomeSession,
		listenerwire.DispatchOutcomeRegistration, listenerwire.DispatchOutcomeOwner, listenerwire.DispatchOutcomeNotFound,
		listenerwire.DispatchOutcomeStoppedRegistration, listenerwire.DispatchOutcomeStillRegistered,
	},
	native.DispatchEndpointSessionsSuccessors: {listenerwire.DispatchOutcomeSuccessors},
	native.DispatchEndpointSessionsRoles:      {listenerwire.DispatchOutcomeRoles},
}

// Series counts and times the requests.
type Series struct {
	requests *metrics.Counter
	seconds  *metrics.FixedHistogram
}

// NewSeries registers the series, which stand at zero also where the endpoints are off.
func NewSeries(met *metrics.Registry) Series {
	series := Series{
		requests: met.NewCounter(dispatchEndpointRequestsMetric, "Requests to the endpoints that a listener with "+EnvDispatchEndpoints+"=on serves for Dispatch, by endpoint and outcome: the outcome of the answer, or dropped for a request whose reply subject is not under Dispatch's prefix, which is answered nothing"),
		seconds:  met.NewFixedHistogram(dispatchEndpointSecondsMetric, "Seconds from a request to an endpoint for Dispatch to its answer, by endpoint", metrics.DefaultBuckets, metrics.Label{Name: "endpoint", Values: native.DispatchEndpoints()}),
	}
	for endpoint, outcomes := range dispatchEndpointOutcomes {
		for _, outcome := range slices.Concat(outcomes, []string{listenerwire.DispatchOutcomeBadRequest, listenerwire.DispatchOutcomeUnavailable, dispatchEndpointDropped}) {
			series.requests.Declare(endpointLabels(endpoint, outcome)...)
		}
	}
	return series
}

func endpointLabels(endpoint, outcome string) [][2]string {
	return [][2]string{{"endpoint", endpoint}, {"outcome", outcome}}
}

// Answers answers a request to an endpoint. It gives the outcome that the series count, and a refusal in
// place of the answer where it has none.
type Answers interface {
	AnswerDispatch(ctx context.Context, endpoint string, request []byte) (outcome string, answer any, refusal *programcalls.DispatchRefusal)
}

// Endpoints are the subscriptions to the endpoints, with the requests under way. Nil serves none.
type Endpoints struct {
	answers       Answers
	client        *bus.Client
	clock         clock.Clock
	logger        *logging.Logger
	series        Series
	replies       string
	subjects      map[string]string
	inFlight      chan struct{}
	subscriptions *bus.QueueSubscriptions
	stopRenewing  context.CancelFunc
	renewed       chan struct{}
	stopped       atomic.Bool
}

// New returns the endpoints of the Dispatch on machineID. They take no request before Start.
func New(answers Answers, client *bus.Client, clk clock.Clock, machineID string, series Series, logger *logging.Logger) (*Endpoints, error) {
	e := &Endpoints{
		answers: answers, client: client, clock: clk, logger: logger, series: series,
		replies:  natsgrant.DispatchEndpointsReplyPrefix(machineID) + ".",
		subjects: map[string]string{},
		inFlight: make(chan struct{}, dispatchEndpointsInFlight),
		renewed:  make(chan struct{}),
	}
	var subjects []string
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(machineID))
		if err != nil {
			return nil, err
		}
		e.subjects[subject] = endpoint
		subjects = append(subjects, subject)
	}
	e.subscriptions = client.QueueSubscriptions(bus.DispatchEndpointsQueue, subjects, e.take)
	return e, nil
}

// Start subscribes, and subscribes again after a refusal and on each new connection, until Stop.
func (e *Endpoints) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	e.stopRenewing = cancel
	go e.keepSubscribed(ctx)
}

func (e *Endpoints) keepSubscribed(ctx context.Context) {
	defer close(e.renewed)
	ticks := clock.NewTicker(e.clock, dispatchEndpointsRenewInterval, false)
	defer ticks.Stop()
	stood, reported := false, ""
	for {
		changed := e.client.ConnectionChanged()
		err := e.subscriptions.Renew()
		if err != nil && err.Error() != reported {
			reported = err.Error()
			e.logger.Warn("listener holds no subscription to an endpoint for Dispatch; it subscribes again",
				slog.Duration("after", dispatchEndpointsRenewInterval), slog.String("error", reported))
		}
		if stands := e.subscriptions.Stand(); stands != stood {
			stood = stands
			if stands {
				reported = ""
				e.logger.Info("listener serves its endpoints for Dispatch")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ticks.C():
			ticks.Took()
			ticks.Next()
		}
	}
}

// Serves is whether the server holds every subscription.
func (e *Endpoints) Serves() bool {
	return e != nil && e.subscriptions.Stand()
}

// Stop takes no further request and waits until ctx ends for those under way. One that arrives all the
// same is told that the listener is busy, so that Dispatch asks again.
func (e *Endpoints) Stop(ctx context.Context) {
	if e == nil {
		return
	}
	defer e.stopped.Store(true)
	e.stopRenewing()
	e.subscriptions.End(ctx.Done())
	select {
	case <-e.renewed:
	case <-ctx.Done():
		select {
		case <-e.renewed:
		default:
			return
		}
	}
	for range cap(e.inFlight) {
		select {
		case e.inFlight <- struct{}{}:
		case <-ctx.Done():
			e.logger.Warn("requests to the endpoints for Dispatch still running at shutdown")
			return
		}
	}
}

func (e *Endpoints) take(msg *nats.Msg) {
	received, endpoint := time.Now(), e.subjects[msg.Subject]
	if !strings.HasPrefix(msg.Reply, e.replies) {
		e.series.requests.Inc(endpointLabels(endpoint, dispatchEndpointDropped)...)
		e.logger.Warn("listener dropped a request to an endpoint for Dispatch, whose reply subject is not Dispatch's",
			append(newEndpointCall(endpoint, msg.Data).named(), slog.String("reply", msg.Reply))...)
		return
	}
	select {
	case e.inFlight <- struct{}{}:
		go e.serve(msg, received, endpoint)
	default:
		e.answer(msg, received, newEndpointCall(endpoint, msg.Data).unavailable(listenerwire.DispatchUnavailableBusy, errEndpointsBusy))
	}
}

func (e *Endpoints) serve(msg *nats.Msg, received time.Time, endpoint string) {
	defer func() { <-e.inFlight }()
	call := newEndpointCall(endpoint, msg.Data)
	if e.stopped.Load() {
		e.answer(msg, received, call.unavailable(listenerwire.DispatchUnavailableBusy, errListenerStopping))
		return
	}
	defer func() {
		if panicked := recover(); panicked != nil {
			e.logger.Error("listener panicked on a request to an endpoint for Dispatch",
				append(call.named(), slog.String("panic", fmt.Sprintf("%T", panicked)), slog.String("stack", string(debug.Stack())))...)
			e.answer(msg, received, call.failed(errEndpointPanicked))
		}
	}()
	outcome, answer, refusal := e.answers.AnswerDispatch(context.Background(), endpoint, msg.Data)
	e.answer(msg, received, call.settle(outcome, answer, refusal))
}

var (
	errEndpointsBusy       = errors.New("this listener serves as many requests as it takes at once")
	errListenerStopping    = errors.New("this listener is stopping")
	errEndpointPanicked    = errors.New("the listener failed on this request")
	errAnswerTooLarge      = errors.New("the answer is larger than a NATS message may be")
	errUnreadableRequestID = errors.New("the request holds no request_id that reads")
)

func (e *Endpoints) answer(msg *nats.Msg, received time.Time, call endpointCall) {
	err := respond(msg, call.body)
	if errors.Is(err, nats.ErrMaxPayload) {
		call = call.unavailable(listenerwire.DispatchUnavailableTooLarge, errAnswerTooLarge)
		err = respond(msg, call.body)
	}
	took := time.Since(received)
	e.series.requests.Inc(endpointLabels(call.endpoint, call.outcome)...)
	e.series.seconds.Observe(took.Seconds(), call.endpoint)
	line := append(call.named(), slog.String("outcome", call.outcome), slog.Int64("took_ms", took.Milliseconds()))
	line = appendHeld(line, "reason", call.reason)
	line = appendHeld(line, "error", call.failure)
	if err != nil {
		e.logger.Warn("listener could not answer a request to an endpoint for Dispatch", append(line, slog.String("answer_error", err.Error()))...)
		return
	}
	e.logger.Info("listener answered a request to an endpoint for Dispatch", line...)
}

func respond(msg *nats.Msg, body any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return msg.Respond(encoded)
}

type endpointCall struct {
	endpoint, requestID, sessionID, asker string
	acts                                  bool

	outcome, reason, failure string
	body                     any
}

func newEndpointCall(endpoint string, request []byte) endpointCall {
	names := listenerwire.ReadDispatchRequestNames(request)
	return endpointCall{endpoint: endpoint, requestID: names.RequestID, sessionID: names.SessionID, asker: names.Asker, acts: names.Acts}
}

func (c endpointCall) named() []slog.Attr {
	line := []slog.Attr{slog.String("endpoint", c.endpoint), slog.String("request_id", c.requestID)}
	return appendHeld(appendHeld(line, "session_id", c.sessionID), "asker", c.asker)
}

func appendHeld(line []slog.Attr, field, text string) []slog.Attr {
	if text == "" {
		return line
	}
	return append(line, slog.String(field, text))
}

func (c endpointCall) with(outcome string, body any) endpointCall {
	c.outcome, c.body = outcome, body
	return c
}

func (c endpointCall) settle(outcome string, answer any, refusal *programcalls.DispatchRefusal) endpointCall {
	switch {
	case refusal == nil:
		return c.with(outcome, answer)
	case refusal.Reason == "":
		return c.badRequest(refusal)
	}
	return c.unavailable(refusal.Reason, refusal)
}

func (c endpointCall) badRequest(err error) endpointCall {
	c.failure = err.Error()
	return c.with(listenerwire.DispatchOutcomeBadRequest, listenerwire.DispatchBadRequest{
		RequestID: c.requestID, Outcome: listenerwire.DispatchOutcomeBadRequest, Error: c.failure,
	})
}

func (c endpointCall) failed(err error) endpointCall {
	if c.acts {
		return c.unavailable(listenerwire.DispatchUnavailableMaybeStored, err)
	}
	return c.unavailable(listenerwire.DispatchUnavailableFailed, err)
}

func (c endpointCall) unavailable(reason string, err error) endpointCall {
	if c.requestID == "" {
		return c.badRequest(errUnreadableRequestID)
	}
	c.reason, c.failure = reason, err.Error()
	return c.with(listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailable{
		RequestID: c.requestID, Outcome: listenerwire.DispatchOutcomeUnavailable,
		Reason: reason, Error: c.failure, RetryAfterMs: listenerwire.DispatchRetryAfterMs,
	})
}
