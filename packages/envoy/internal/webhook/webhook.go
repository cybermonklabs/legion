package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type webhookLine struct {
	http.ResponseWriter
	route               eventline.WebhookRoute
	event, action, hook string
	bodyBytes           int
	status              int
	stored, duplicate   bool
	observation         eventline.Observation
}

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

type HandlerOption func(*handlerWaits)

type handlerWaits struct {
	slackAnswer, slackRoom       time.Duration
	slackClock, slackAnswerClock clock.Clock
	repeatGuard                  *RepeatGuard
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

func WithSlackAnswerBudget(wait time.Duration) HandlerOption {
	return func(w *handlerWaits) { w.slackAnswer = wait }
}

func WithSlackClock(c clock.Clock) HandlerOption {
	return func(w *handlerWaits) { w.slackClock = c }
}

func WithSlackAnswerClock(c clock.Clock) HandlerOption {
	return func(w *handlerWaits) { w.slackAnswerClock = c }
}

func WithSlackRoomWait(wait time.Duration) HandlerOption {
	return func(w *handlerWaits) { w.slackRoom = wait }
}

type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
	MaxPayload(ctx context.Context) (int64, bool)
}

func deliveryFailed(w http.ResponseWriter, action string, err error, on failedOn) {
	result, status, answer := failureOutcome(err)
	log.Print(failureLine(action, result, err, on))
	answerFailure(w, err, status, answer)
}

// answerFailure answers a delivery the route did not take. A 503 is the listener's refusal form, a
// JSON listenerwire.APIError whose code names why (failureCode), so a reader of the delivery's
// answer tells the causes apart without its words; GitHub and Slack read only the status. Another
// status is answered in plain text.
func answerFailure(w http.ResponseWriter, err error, status int, answer string) {
	if status != http.StatusServiceUnavailable {
		http.Error(w, answer, status)
		return
	}
	if errors.Is(err, bus.ErrStoreFull) {
		w.Header().Set("Retry-After", "1")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: failureCode(err), Error: answer})
}

// failureCode names why a delivery failed with a 503, as the listener's /v1 routes name the same
// answer of the bus: an earlier publish of the same delivery still in process, or one whose
// acknowledgement was lost, may have stored it; a full store stored nothing; a subject the
// deployed stream does not capture sent nothing; a record that changed under every attempt of a
// write is a store conflict; anything else is the bus, or a bucket on it, not answering.
func failureCode(err error) string {
	switch {
	case errors.Is(err, errRepeatActive), errors.Is(err, bus.ErrDuplicateInProcess), errors.Is(err, bus.ErrUnacknowledged):
		return listenerwire.CodeMaybeStored
	case errors.Is(err, bus.ErrStoreFull):
		return listenerwire.CodeStreamFull
	case errors.Is(err, bus.ErrSubjectNotDeployed):
		return listenerwire.CodeNotSent
	case bus.IsCASConflict(err):
		return listenerwire.CodeStoreConflict
	}
	return listenerwire.CodeBusUnanswered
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
	case errors.Is(err, bus.ErrStoreFull):
		return "failed", http.StatusServiceUnavailable, fmt.Sprintf("%s: %s", bus.StoreFullPrefix, err)
	}
	return "failed", http.StatusServiceUnavailable, "service unavailable"
}
