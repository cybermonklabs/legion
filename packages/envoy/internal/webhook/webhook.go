package webhook

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// webhookLine is the line of one delivery whose signature checked (eventline.Webhook), which its
// handler writes as it returns, with the result its answer gave the delivery. It is the writer the
// route answers through from that moment, and keeps the first status the route commits, so any
// answer of 400 or more, whatever code wrote it, makes the delivery refused, as the intake
// receiver writes one. Each publish of the delivery tells it what the stream answered (published),
// so a delivery of many topics takes one result as publishResult names each publish's: stored
// where any stored a message, duplicate where every one answered a copy the stream held already;
// one that published nothing and recorded nothing is ignored. A check run the CI record took
// carries what the record made of it (observation).
type webhookLine struct {
	http.ResponseWriter
	route               eventline.WebhookRoute
	event, action, hook string
	bodyBytes           int
	status              int
	stored, duplicate   bool
	observation         eventline.Observation
}

// commit keeps status where it is the route's first final one; an informational status is none.
func (l *webhookLine) commit(status int) {
	if l.status == 0 && status >= http.StatusOK {
		l.status = status
	}
}

func (l *webhookLine) WriteHeader(status int) {
	l.commit(status)
	l.ResponseWriter.WriteHeader(status)
}

func (l *webhookLine) Write(body []byte) (int, error) {
	l.commit(http.StatusOK)
	return l.ResponseWriter.Write(body)
}

func (l *webhookLine) Unwrap() http.ResponseWriter { return l.ResponseWriter }

// published takes one publish's answer: the stream stored the message, or held it already.
func (l *webhookLine) published(duplicate, resent bool) {
	if publishResult(duplicate, resent) == "duplicate" {
		l.duplicate = true
	} else {
		l.stored = true
	}
}

func (l *webhookLine) result() eventline.WebhookResult {
	switch {
	case l.status >= http.StatusBadRequest:
		return eventline.WebhookRefused
	case l.stored:
		return eventline.WebhookStored
	case l.duplicate:
		return eventline.WebhookDuplicate
	}
	return eventline.WebhookIgnored
}

func (l *webhookLine) write() {
	if l.observation != "" {
		eventline.NewCheckRunWebhook(l.action, l.hook, l.result(), l.bodyBytes, l.observation).Write()
		return
	}
	eventline.NewWebhook(l.route, l.event, l.action, l.hook, l.result(), l.bodyBytes).Write()
}

// HandlerOption configures one provider for the lifetime of a handler.
type HandlerOption func(*handlerWaits)

type handlerWaits struct {
	slackAnswer, slackRoom       time.Duration
	slackClock, slackAnswerClock clock.Clock
}

func webhookWaits(opts []HandlerOption) handlerWaits {
	waits := handlerWaits{
		slackAnswer:      SlackAnswerBudget,
		slackRoom:        SlackRoomWait,
		slackClock:       clock.Real(),
		slackAnswerClock: clock.Real(),
	}
	for _, opt := range opts {
		opt(&waits)
	}
	return waits
}

// WithSlackAnswerBudget sets the time a Slack handler has to answer a delivery.
func WithSlackAnswerBudget(wait time.Duration) HandlerOption {
	return func(w *handlerWaits) { w.slackAnswer = wait }
}

// WithSlackClock sets the clock for the Slack signature window. By default, the handler
// uses the real clock. This option does not affect the handler's timeouts.
func WithSlackClock(c clock.Clock) HandlerOption {
	return func(w *handlerWaits) { w.slackClock = c }
}

// WithSlackAnswerClock sets the clock a Slack handler's answer budget (WithSlackAnswerBudget) runs
// on. By default it is the real clock; a test whose verdict is not the budget's sets a clock it
// does not move, so a loaded machine ends no publish the test waits for.
func WithSlackAnswerClock(c clock.Clock) HandlerOption {
	return func(w *handlerWaits) { w.slackAnswerClock = c }
}

// WithSlackRoomWait sets how long a Slack handler waits for room in the shared body budget.
func WithSlackRoomWait(wait time.Duration) HandlerOption {
	return func(w *handlerWaits) { w.slackRoom = wait }
}

// Publisher publishes a webhook's envelopes, each within the context its handler gives it, which
// carries the request's own end and the route's budget for its caller
// (*bus.Client.PublishEachWithin, which also keeps the bus's own five-second bound). It calls
// published, when that is not nil, once for each topic it published the envelope on, with the
// stream's acknowledgement there (bus.StoredAck): whether the stream already held the envelope
// under its Nats-Msg-Id, and whether that answer is to the bus's resend after the connection's
// loss took its first send's answer, which may have stored that very copy. It reports the
// envelope's own topic, and any copy it publishes beside it (ghrename.Publisher's copy under a
// repository's former name). The GitHub route logs one `github published` line for each.
//
// MaxPayload is the max payload of the hub it publishes to, and whether it could read one
// (*bus.Client.MaxPayload): the GitHub route weighs an envelope that carries GitHub's body against
// it before the publish, and sends the body's marker in its place when the envelope is within
// contracts.GithubBodyHeadroom of it.
type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
	MaxPayload(ctx context.Context) (int64, bool)
}

// deliveryFailed answers a delivery whose envelope the listener did not publish, and logs
// `<action> refused`, `<action> in process` or `<action> failed` (failureOutcome), naming the
// delivery as on (failedOn). A Slack delivery logs it on every attempt; a GitHub delivery logs it
// once (failedDeliveries).
func deliveryFailed(w http.ResponseWriter, action string, err error, on failedOn) {
	result, status, answer := failureOutcome(err)
	log.Print(failureLine(action, result, err, on))
	http.Error(w, answer, status)
}

// failedOn names the delivery a failure line is about: the sender's id of it (GitHub's
// X-GitHub-Delivery, Slack's event_id), its event, and the topic whose publish failed, empty where
// the failure is no publish of one topic (a CI record, a delivery refused before its envelope was
// built).
type failedOn struct{ delivery, event, topic string }

// failureLine is the line a failed delivery logs, `<action> <result>: <error>` and then on's
// fields, `delivery="<id>" event="<event>"` and `topic=<topic>` where on names one. The event is
// quoted, as the identity line quotes it: a sender sets X-GitHub-Event, which no signature covers,
// so a quoted value cannot add a field of its own to the line. Its `refused` and `failed` results
// are what the listener's `webhook-refused` and `publish-failure` alarms count, which read the
// line's first words, so on's fields come after the error, never before.
// A GitHub delivery that fails again logs this same line behind its own `redelivery <delivery>: `
// prefix (*failedDeliveries.logFailure), which no alarm counts, so both lines are written here.
func failureLine(action, result string, err error, on failedOn) string {
	line := fmt.Sprintf("%s %s: %v delivery=%q event=%q", action, result, err, on.delivery, on.event)
	if on.topic != "" {
		line += " topic=" + on.topic
	}
	return line
}

// failureOutcome is how a delivery whose envelope, or CI observation, the listener did not publish
// is logged and answered. A refusal (bus.ErrRefused: too large to publish whole, or a subject NATS
// does not accept) is refused the same way on every redelivery while the server's limits stand,
// so it is a 422 `refused`, and its answer is the error, which says why; Dispatch's redelivery
// sweep asks for it again like any failed delivery. Any other failure may pass on a redelivery,
// so it is a 503 `failed`. A stream at its byte limit (bus.ErrStreamFull) is such a failure: it
// takes the redelivery once age has made room, and until then that is a 503 as well. The
// listener's `webhook-refused` and `publish-failure` alarms count these lines.
//
// A publish a clustered stream refused because an earlier publish under the same message id, an
// earlier delivery of the same event, is still in process (bus.ErrDuplicateInProcess) is no
// failure: that publish stores the one copy. It is logged `in process`, which neither alarm
// counts, and answered as a failure is, 503, since this request did not see the copy stored; a
// redelivery, where its sender makes one, is answered 200 with that copy as a duplicate.
func failureOutcome(err error) (result string, status int, answer string) {
	switch {
	case errors.Is(err, bus.ErrRefused):
		return "refused", http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, bus.ErrDuplicateInProcess):
		return "in process", http.StatusServiceUnavailable, "service unavailable"
	}
	return "failed", http.StatusServiceUnavailable, "service unavailable"
}
