package outbox

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// SendTimeMetric is the histogram of the time from an event's commit to the moment one of its
// sends reached its destination, by the destination's kind.
const SendTimeMetric = "envoy_dispatch_outbox_send_seconds"

// EventsPublishedMetric is the counter of the events whose record moved published_at from null to
// set (recordBatch): each unique Envoy message the outbox closed.
const EventsPublishedMetric = "envoy_dispatch_outbox_events_published_total"

// The destination kinds SendTimeMetric is labelled by: an owner's topic family, a session's agent
// subject, a role's forward to its holder (a handover of a kept copy among them) and a copy kept on
// a role's kept lane.
const (
	sendOwnerTopic  = "owner_topic"
	sendSession     = "session"
	sendRoleForward = "role_forward"
	sendRoleKept    = "role_kept"
)

// SendTimes is SendTimeMetric's series, one for each destination kind (Deps.SendTimes). A nil one
// observes nothing.
type SendTimes struct {
	ownerTopic, session, roleForward, roleKept *metrics.HistogramSeries
}

// NewSendTimes registers SendTimeMetric on registry, with metrics.LimitBuckets, whose last bound
// keeps a send whose event's commit time never came in the +Inf bucket alone
// (events.LiveDelivery.DeliveredOn).
func NewSendTimes(registry *metrics.Registry) *SendTimes {
	histogram := registry.NewHistogram(SendTimeMetric,
		"The time from an event's commit, on the process that committed it, to the moment the outbox's send of it reached a destination, by the destination's kind: owner_topic, session, role_forward (a forward to a role's holder, a kept copy's handover among them) or role_kept (a copy kept on a role's kept lane). A send whose event's commit time did not arrive within 60 s is in the +Inf bucket.",
		metrics.LimitBuckets)
	series := func(kind string) *metrics.HistogramSeries {
		return histogram.Series([2]string{"destination", kind})
	}
	return &SendTimes{
		ownerTopic: series(sendOwnerTopic), session: series(sendSession),
		roleForward: series(sendRoleForward), roleKept: series(sendRoleKept),
	}
}

// series is the series of destination kind kind.
func (s *SendTimes) series(kind string) *metrics.HistogramSeries {
	switch kind {
	case sendOwnerTopic:
		return s.ownerTopic
	case sendSession:
		return s.session
	case sendRoleForward:
		return s.roleForward
	default:
		return s.roleKept
	}
}

// plainSendKind is the destination kind of a send published to subject itself, with no role
// forward: an owner's topic family or a session's agent subject (destinationKey).
func plainSendKind(subject string) string {
	if destinationKey(subject) == ownerTopicKey {
		return sendOwnerTopic
	}
	return sendSession
}

// observeSend observes one send of event eventID that reached a destination of kind, answered at
// at, from the event's commit time on the broker's timer of live deliveries: a send made before its
// stamp came waits for it, as a live delivery does (events.LiveDelivery.DeliveredOn). A Deps with
// no SendTimes, or a broker that times nothing, observes nothing.
func (d Deps) observeSend(kind string, eventID int64, at time.Time) {
	if d.SendTimes == nil {
		return
	}
	d.Broker.Delivery().DeliveredOn(d.SendTimes.series(kind), eventID, at)
}
