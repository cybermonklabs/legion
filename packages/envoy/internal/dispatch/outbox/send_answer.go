//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

func awaitAnswer(ctx context.Context, answer <-chan bus.Answer) bus.Answer {
	select {
	case got := <-answer:
		return got
	default:
	}
	select {
	case got := <-answer:
		return got
	case <-ctx.Done():
		return bus.Answer{Err: ctx.Err(), At: time.Now()}
	}
}

type sendOutcome int

const (
	sendReached sendOutcome = iota
	sendRefused
	sendReleased
	sendFailed
)

type sendVerdict struct {
	outcome sendOutcome
	delay   time.Duration
}

func judgeSend(ctx context.Context, deps Deps, err error, forward *roleForward, what string, attrs ...any) sendVerdict {
	switch {
	case err == nil:
		return sendVerdict{outcome: sendReached}
	case errors.Is(err, bus.ErrWindowDeadline):
		return sendVerdict{outcome: sendReleased}
	case errors.Is(err, bus.ErrPublishDenied):
		deps.countPublishFailure("denied")
	case errors.Is(err, bus.ErrRefused):
		deps.countPublishFailure("refused")
		slog.Error("dispatch outbox: "+what+" refused", append(attrs, "error", err)...)
		return sendVerdict{outcome: sendRefused}
	case forward != nil && forward.err != nil:
		deps.countPublishFailure("holder")
	case forwardUnanswered(forward != nil, err):
		deps.countPublishFailure("unanswered")
	case !lostToContextEnd(ctx, err):
		deps.countPublishFailure("failed")
	}
	slog.Error("dispatch outbox: publish "+what, append(attrs, "error", err)...)
	if errors.Is(err, bus.ErrUnavailable) {
		return sendVerdict{outcome: sendReleased, delay: retry.BaseDelay}
	}
	return sendVerdict{outcome: sendFailed}
}

func failedAttempt(attempts int, what string, attrs ...any) {
	if attempts == retry.DeadLetterAttempts {
		slog.Error("dispatch outbox: "+what+" reached dead-letter threshold", append(attrs, "attempts", attempts)...)
	}
}

func publishAt(deps Deps, sender bus.Sender, item contracts.Envelope) <-chan bus.Answer {
	if timed, ok := sender.(bus.TimedSender); ok {
		return timed.PublishAsyncAt(item)
	}
	return stampAnswer(deps, sender.PublishAsync(item))
}

func publishObservedAt(deps Deps, sender bus.Sender, item contracts.Envelope, eventID int64) <-chan bus.Answer {
	answer := publishAt(deps, sender, item)
	if deps.SendTimes == nil {
		return answer
	}
	kind := plainSendKind(item.Topic)
	observed := make(chan bus.Answer, 1)
	arrived := func(got bus.Answer) {
		if got.Err == nil {
			deps.observeSend(kind, eventID, got.At)
		}
		observed <- got
	}
	select {
	case got := <-answer:
		arrived(got)
	default:
		go func() { arrived(<-answer) }()
	}
	return observed
}

func publishStoredAt(deps Deps, sender bus.Sender, subject string, item contracts.Envelope, msgID string) <-chan bus.Answer {
	if timed, ok := sender.(bus.TimedSender); ok {
		return timed.PublishStoredAsyncAt(subject, item, msgID)
	}
	return stampAnswer(deps, sender.PublishStoredAsync(subject, item, msgID))
}

func requestAt(deps Deps, sender bus.Sender, subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan bus.Answer {
	if timed, ok := sender.(bus.TimedSender); ok {
		return timed.RequestAt(subject, item, opts)
	}
	return stampAnswer(deps, sender.Request(subject, item, opts))
}

func stampAnswer(deps Deps, plain <-chan error) <-chan bus.Answer {
	answer := make(chan bus.Answer, 1)
	select {
	case err := <-plain:
		answer <- bus.Answer{Err: err, At: deps.Broker.Now()}
		return answer
	default:
	}
	go func() {
		err := <-plain
		answer <- bus.Answer{Err: err, At: deps.Broker.Now()}
	}()
	return answer
}
