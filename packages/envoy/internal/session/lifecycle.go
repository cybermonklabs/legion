package session

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// SessionStartsMetric, SessionEndsMetric and SessionUnansweredWritesMetric name the native session
// registration lifecycle counts. An unanswered write's kind is UnansweredStart for a start's write
// and its end's how (EndCleanStop, EndReaped) for an end's delete.
const (
	SessionStartsMetric           = "envoy_session_starts_total"
	SessionEndsMetric             = "envoy_session_ends_total"
	SessionUnansweredWritesMetric = "envoy_session_unanswered_writes_total"
	EndCleanStop                  = "clean_stop"
	EndReaped                     = "reaped"
	UnansweredStart               = "start"
)

// LifecycleCounts counts the registry's native registration writes and removals, each once, in the
// closure of its native call and whatever that call's caller then answers: a start or an end whose
// write the bucket answered as landed, and an unanswered write of its kind for one the native call
// left unknown (unanswered). Cache changes are not lifecycle events: every listener observes them,
// and MaxAge removes rows without a native delete.
type LifecycleCounts struct {
	starts     *metrics.FixedCounter
	ends       *metrics.FixedCounter
	unanswered *metrics.FixedCounter
}

// NewLifecycleCounts registers the process-local lifecycle counters. No session identity is a label.
func NewLifecycleCounts(met *metrics.Registry) *LifecycleCounts {
	return &LifecycleCounts{
		starts: met.NewFixedCounter(SessionStartsMetric, "Registration writes answered as landed whose winning attempt found no registration"),
		ends:   met.NewFixedCounter(SessionEndsMetric, "Native removals of present session registrations answered as landed, by how they ended; MaxAge expiry is not counted", metrics.Label{Name: "how", Values: []string{EndCleanStop, EndReaped}}),
		unanswered: met.NewFixedCounter(SessionUnansweredWritesMetric,
			"Native registration writes and removals that would count a start or an end, by kind, whose answer left unknown whether they landed; added to the starts or the ends of the same kind, a reading's upper bound",
			metrics.Label{Name: "kind", Values: []string{UnansweredStart, EndCleanStop, EndReaped}}),
	}
}

// WithSessionLifecycle records native registration starts, ends and unanswered writes on counts,
// which must not change after the registry opens. A nil counts records nothing.
func WithSessionLifecycle(counts *LifecycleCounts) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.lifecycle = counts }
}

func (c *LifecycleCounts) started() {
	if c != nil {
		c.starts.Inc()
	}
}

func (c *LifecycleCounts) ended(how string) {
	if c != nil {
		c.ends.Inc(how)
	}
}

// unansweredWrite counts err, the answer of a native write that would count a start or an end of
// kind, as an unanswered write of kind where it leaves unknown whether the write landed
// (unanswered).
func (c *LifecycleCounts) unansweredWrite(kind string, err error) {
	if c != nil && unanswered(err) {
		c.unanswered.Inc(kind)
	}
}

// unanswered reports whether err, the answer of a native registry write or delete whose bounded
// call started, leaves unknown whether the write landed. A loss the bus proves unsent
// (bus.RequestUnsent) sent nothing. A context's end is unanswered, whichever context ended: the
// caller's, the earlier deadline bus.KeyValue sends a write under, or nats.go's own wait on a
// context with no deadline, also where the call may have ended before its send. Any other error
// is unanswered unless it proves the write did not land (refusedWrite).
func unanswered(err error) bool {
	switch {
	case err == nil, bus.RequestUnsent(err):
		return false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return true
	}
	return !refusedWrite(err)
}

// refusedWrite reports whether err is an answer that proves a write did not land: the server's own
// answer (an API error in either nats.go package's type, a jetstream sentinel that carries one
// unwrapping to it, and a compare-and-swap conflict), no stream answering the write after the bus's
// sends again (no responders), the server's refusal under the connection's grant
// (bus.ErrPublishDenied), and a refusal before anything was sent (bus.ErrRefused: a key past its
// bound or outside nats.go's alphabet, a value too large; bus.ErrReconnecting: a send nats.go
// refused while it reconnects). The loss of the connection after the send, nats.ErrConnectionClosed
// at a shutdown and every wait that ran out are none of them.
func refusedWrite(err error) bool {
	var apiErr *nats.APIError
	var jsAPIErr *jetstream.APIError
	return errors.As(err, &apiErr) || errors.As(err, &jsAPIErr) || bus.IsCASConflict(err) ||
		errors.Is(err, nats.ErrNoResponders) || errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse) ||
		errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrReconnecting)
}
