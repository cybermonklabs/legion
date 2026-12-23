package webhook

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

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

func deliveryFailed(w http.ResponseWriter, action string, err error, on failedOn) {
	result, status, answer := failureOutcome(err)
	log.Print(failureLine(action, result, err, on))
	http.Error(w, answer, status)
}

type failedOn struct{ delivery, event, topic string }

func failureLine(action, result string, err error, on failedOn) string {
	line := fmt.Sprintf("%s %s: %v delivery=%q event=%q", action, result, err, on.delivery, on.event)
	if on.topic != "" {
		line += " topic=" + on.topic
	}
	return line
}

func failureOutcome(err error) (result string, status int, answer string) {
	switch {
	case errors.Is(err, bus.ErrRefused):
		return "refused", http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, bus.ErrDuplicateInProcess):
		return "in process", http.StatusServiceUnavailable, "service unavailable"
	}
	return "failed", http.StatusServiceUnavailable, "service unavailable"
}
