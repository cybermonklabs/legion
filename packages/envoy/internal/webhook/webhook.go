package webhook

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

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

func answerFailure(w http.ResponseWriter, err error, status int, answer string) {
	if errors.Is(err, bus.ErrStoreFull) {
		w.Header().Set("Retry-After", "1")
	}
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
	case errors.Is(err, bus.ErrStoreFull):
		return "failed", http.StatusServiceUnavailable, fmt.Sprintf("%s: %s", bus.StoreFullPrefix, err)
	}
	return "failed", http.StatusServiceUnavailable, "service unavailable"
}
