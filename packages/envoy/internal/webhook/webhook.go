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
	// storeFull answers a delivery a full store refused (WithStoreFullAnswer); nil answers it as
	// any other failure.
	storeFull func(store string, err error) string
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

// WithStoreFullAnswer sets how a handler answers a delivery whose record or publish a full store
// refused (bus.ErrStoreFull, the store named by bus.FullStoreName): 503 with Retry-After: 1 and the
// text answer returns for that store and error, and answer is where the caller counts the refusal
// (cmd/listener's storeFullText and envoy_listener_store_full_refusals_total). The delivery is
// still logged as every failed one is (failureOutcome), and its sender redelivers it once the
// store has room. Without this option such a delivery is answered as any other failure.
func WithStoreFullAnswer(answer func(store string, err error) string) HandlerOption {
	return func(w *handlerWaits) { w.storeFull = answer }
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
type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
}

// deliveryFailed answers a delivery whose envelope the listener did not publish, and logs
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// `<action> refused`, `<action> in process` or `<action> failed` (failureOutcome), naming the
// delivery as on (failedOn). A Slack delivery logs it on every attempt; a GitHub delivery logs it
// once (failedDeliveries).
func deliveryFailed(w http.ResponseWriter, action string, err error, on failedOn) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// `<action> refused`, `<action> in process` or `<action> failed` (failureOutcome). A Slack
// delivery logs it on every attempt; a GitHub delivery logs it once (failedDeliveries).
func deliveryFailed(w http.ResponseWriter, action string, err error) {
=======
// `<action> refused`, `<action> in process` or `<action> failed` (failureOutcome). A Slack
// delivery logs it on every attempt; a GitHub delivery logs it once (failedDeliveries). storeFull
// is the handler's answer to a full store (WithStoreFullAnswer, answerFailure).
func deliveryFailed(w http.ResponseWriter, action string, err error, storeFull func(store string, err error) string) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	result, status, answer := failureOutcome(err)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	log.Print(failureLine(action, result, err, on))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	log.Print(failureLine(action, result, err))
=======
	log.Print(failureLine(action, result, err))
	answerFailure(w, err, status, answer, storeFull)
}

// answerFailure writes the answer to a delivery that failed with err, status and answer as
// failureOutcome gave them, unless storeFull is set and a full store refused the delivery's write
// (bus.FullStoreName): then the 503 with Retry-After: 1 whose text storeFull gives, which counts
// the refusal (WithStoreFullAnswer).
func answerFailure(w http.ResponseWriter, err error, status int, answer string, storeFull func(store string, err error) string) {
	if store, full := bus.FullStoreName(err); full && storeFull != nil {
		w.Header().Set("Retry-After", "1")
		http.Error(w, storeFull(store, err), http.StatusServiceUnavailable)
		return
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
// prefix (*failedDeliveries.deliveryFailed), which no alarm counts, so both lines are written here.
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
// so it is a 503 `failed`. A full store (bus.ErrStoreFull: the stream at its byte limit,
// bus.ErrStreamFull, or the CI store's bucket at its) is such a failure: it takes the redelivery
// once age has made room, and until then that is a 503 as well, which a handler built
// WithStoreFullAnswer answers with Retry-After and the store named (answerFailure). The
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
