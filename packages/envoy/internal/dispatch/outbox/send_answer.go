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

// awaitAnswer is the answer a pass's send gave: one already in is read before ctx is, so a stopping
// process records what NATS accepted, and a send still unanswered when ctx ends answers ctx's
// error. The fallback pass (publishFallbackCopies) and the expiry pass (keepExpiredCopiesAgain)
// both read their sends through it.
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
	// sendRefused: NATS refuses the send however often it is sent (bus.ErrRefused); the row
	// settles, since nothing a later send does would be taken, and its pass says what that means
	// for the row.
	sendRefused
	// sendReleased: the send is no failure of the row, so it counts no attempt; the row's claim is
	// released and it is due again after sendVerdict.delay. The hold's deadline refused the send
	// before it left this process (bus.ErrWindowDeadline): due at once, and the next pass to claim
	// it decides it. NATS could not be reached (bus.ErrUnavailable): due after retry.BaseDelay, as
	// an event's batch waits for the connection.
	sendReleased
	sendFailed
)

type sendVerdict struct {
	outcome sendOutcome
	delay   time.Duration
}

// judgeSend is the one reading of a pass's send answer, err: what the pass does with the row
// (sendVerdict), the count of a send that did not reach NATS, by the batch's own rule (sendChains,
// forwardUnanswered), and the log line of a send that was refused or failed, which names the row
// by what and attrs. forward is the row's role-route send - a forward to the role's holder or a
// keep on its kept lane, both a "forward" as the batch counts one (a destination with a role
// forward) - and nil for a plain publish.
//
// A send the server refused under this connection's own publish permissions is a denial; one NATS
// refuses for good is refused; a role-route send whose holder's resolution held it pending
// (roleForward.err) sent nothing and is counted under that holder; a role-route send the stream
// never acknowledged is unanswered; every other failure is failed, save an answer a stopping
// process stopped waiting for, which says nothing of NATS and counts nothing. A send the hold's
// deadline refused counts nothing and logs nothing.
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

// failedAttempt reports a row's failed attempt, its attempts'th: the attempt that brings a row's
// count to retry.DeadLetterAttempts, the threshold the event scan logs at, is logged at Error with
// attrs naming the row, and the row is retried on the same schedule after it (retry.Delay of its
// count). Nothing about a send failing is permanent, so no row is given up here.
func failedAttempt(attempts int, what string, attrs ...any) {
	if attempts == retry.DeadLetterAttempts {
		slog.Error("dispatch outbox: "+what+" reached dead-letter threshold", append(attrs, "attempts", attempts)...)
	}
}

// The outbox's sends go through these three, which take sender's timed answers (bus.TimedSender),
// stamped by the bus as each answer came, so a send answered while the outbox was still reading an
// earlier one of the window carries its own moment. The bus's window is a bus.TimedSender in
// production; a sender that is not one, a test's stand-in, has its plain answer stamped on the
// broker's clock as it is taken (stampAnswer).

func publishAt(deps Deps, sender bus.Sender, item contracts.Envelope) <-chan bus.Answer {
	if timed, ok := sender.(bus.TimedSender); ok {
		return timed.PublishAsyncAt(item)
	}
	return stampAnswer(deps, sender.PublishAsync(item))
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

// stampAnswer is plain's answer, stamped with the broker's clock as it is taken. An answer already
// in when the send returns is in at once here too, as the bus's own timed answer of a send that
// failed before anything waited is (bus.timedOutcomeOf): the batch takes the answers already in
// first, in the order its chains were planned (firstAnswered), so a late copy would reorder it.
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
