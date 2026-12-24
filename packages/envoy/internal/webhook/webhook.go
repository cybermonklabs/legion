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
