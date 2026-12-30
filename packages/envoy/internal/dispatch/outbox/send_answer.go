//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

var (
	errPastHoldDeadline = bus.ErrWindowDeadline
	// errSendRefused is not envoybus.ErrRefused, which is a missing right: that send is tried again.
	errSendRefused = bus.ErrRefused
)

func awaitAnswer(ctx context.Context, answer <-chan error) error {
	select {
	case err := <-answer:
		return err
	default:
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// refusedAtOnce answers the refusal that answer already holds, or else the answer to await. The bus
// client refuses a message over the size limit before it sends anything, so its caller can still
// send something smaller in the message's place.
func refusedAtOnce(answer <-chan error) (refusal error, await <-chan error) {
	select {
	case err := <-answer:
		if errors.Is(err, errSendRefused) {
			return err, nil
		}
		return nil, failedAnswer(err)
	default:
		return nil, answer
	}
}

type sendOutcome int

const (
	sendReached sendOutcome = iota
	sendRefused
	// sendEnded: the role service gave the copy up, and would give its stand-in up too.
	sendEnded
	sendPastLimit
	sendReleased
	sendFailed
)

type sendVerdict struct {
	outcome sendOutcome
	delay   time.Duration
}

func judgeSend(ctx context.Context, deps Deps, err error, what string, attrs ...any) sendVerdict {
	switch {
	case err == nil:
		return sendVerdict{outcome: sendReached}
	case errors.Is(err, bus.ErrWindowDeadline), lostToContextEnd(ctx, err):
		return sendVerdict{outcome: sendReleased}
	case errors.Is(err, errPastRoleLimit):
		return sendVerdict{outcome: sendPastLimit}
	case errors.Is(err, errKeepHeldBack):
		return sendVerdict{outcome: sendReleased, delay: retry.BaseDelay}
	case errors.Is(err, errNoRunningController):
		return sendVerdict{outcome: sendReleased, delay: mentionPendingDelay}
	case errors.As(err, new(roleServiceWait)):
		deps.countPublishFailure("role_service")
		slog.Info(eventAwaitsRoleService, append(attrs, "error", err)...)
		return sendVerdict{outcome: sendFailed}
	case errors.Is(err, bus.ErrPublishDenied):
		deps.countPublishFailure("denied")
	case errors.Is(err, errSendRefused):
		deps.countPublishFailure("refused")
		if _, final := endedForGood(err); final {
			return sendVerdict{outcome: sendEnded}
		}
		slog.Error("dispatch outbox: "+what+" refused", append(attrs, "error", err)...)
		return sendVerdict{outcome: sendRefused}
	case forwardUnanswered(true, err):
		deps.countPublishFailure("unanswered")
	default:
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
