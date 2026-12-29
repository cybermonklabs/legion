package outbox

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
)

// SendTimeMetric is the histogram of the time from an event's created_at to the moment the outbox
// reads that one of its sends reached its destination, by the destination's kind.
const SendTimeMetric = "envoy_dispatch_outbox_send_seconds"

// EventsPublishedMetric is the counter of the events whose record moved published_at from null to
// set (recordBatch): each unique Envoy message the outbox closed.
const EventsPublishedMetric = "envoy_dispatch_outbox_events_published_total"

const (
	sendOwnerTopic     = "owner_topic"
	sendSession        = "session"
	sendTaskDependency = "task_dependency"
	sendRoleForward    = "role_forward"
	sendRoleKept       = "role_kept"
)

// SendTimes is SendTimeMetric's series, one for each destination kind (Deps.SendTimes). A nil one
// observes nothing.
type SendTimes struct {
	ownerTopic, session, taskDependency, roleForward, roleKept *metrics.HistogramSeries
}

// NewSendTimes registers SendTimeMetric on registry.
func NewSendTimes(registry *metrics.Registry) *SendTimes {
	histogram := registry.NewHistogram(SendTimeMetric,
		"The time from an event's created_at, the start of the transaction that wrote it, to the moment the outbox reads that a send of it reached a destination, by the destination's kind: owner_topic, session, task_dependency (the wake of an issue whose task depends on the event's), role_forward (a forward to a role's holder, a kept copy's handover among them) or role_kept (a copy kept on a role's kept lane). What the transaction took to commit is in it, and it is never below 0.",
		metrics.LimitBuckets)
	series := func(kind string) *metrics.HistogramSeries {
		return histogram.Series([2]string{"destination", kind})
	}
	return &SendTimes{
		ownerTopic: series(sendOwnerTopic), session: series(sendSession), taskDependency: series(sendTaskDependency),
		roleForward: series(sendRoleForward), roleKept: series(sendRoleKept),
	}
}

func (s *SendTimes) series(kind string) *metrics.HistogramSeries {
	switch kind {
	case sendOwnerTopic:
		return s.ownerTopic
	case sendSession:
		return s.session
	case sendTaskDependency:
		return s.taskDependency
	case sendRoleForward:
		return s.roleForward
	default:
		return s.roleKept
	}
}

func plainSendKind(subject string) string {
	switch key := destinationKey(subject); {
	case key == ownerTopicKey:
		return sendOwnerTopic
	case strings.HasPrefix(key, dispatchTopicPrefix):
		return sendTaskDependency
	default:
		return sendSession
	}
}

func (d Deps) observeSend(kind string, created, read time.Time) {
	if d.SendTimes == nil {
		return
	}
	d.SendTimes.series(kind).Observe(max(read.Sub(created), 0).Seconds())
}

func eventCreatedAt(item contracts.Envelope) time.Time { return time.UnixMilli(item.IssuedAt) }

func (s *chainSend) acknowledgedAt(window bus.Sender) time.Time {
	if s.busAnswer == nil {
		return s.relayedAt
	}
	return window.AcknowledgedAt(s.busAnswer)
}

// acknowledgedAt is when the bus read the last acknowledgement of the event's sends. It is false for an
// event that this batch sent nothing of, and for one with a send whose acknowledgement has no known time,
// such as an intent whose listener answered that it delivered nothing: the last of the others may be earlier.
func (e *batchEvent) acknowledgedAt(window bus.Sender) (last time.Time, known bool) {
	for _, send := range e.sends {
		if send.state != reached || !send.sent() {
			continue
		}
		at := send.acknowledgedAt(window)
		if at.IsZero() {
			return time.Time{}, false
		}
		if at.After(last) {
			last = at
		}
	}
	return last, !last.IsZero()
}

func (d Deps) observePublished(settled []*batchEvent, holds bool, window bus.Sender, acknowledged *events.DeliveryGroup) {
	if acknowledged == nil {
		return
	}
	for _, event := range settled {
		if !event.outcome.marks(holds) {
			continue
		}
		at, known := event.acknowledgedAt(window)
		if !known {
			d.Broker.Delivery().Untimed(events.DeliveredBus, events.UntimedNoBusAnswer)
			continue
		}
		acknowledged.Delivered(events.DeliveredBus, event.event.ID, event.event.CreatedAt, at)
	}
}

const sentBatchMessage = "dispatch outbox: sent batch"

func (b batchResult) sentLine(instance uuid.UUID) []any {
	return []any{"instance", instance, "sent", b.sent, "published", b.published,
		"first_id", b.firstID, "last_id", b.lastID, "started", b.started}
}

// commitToAck is what the line says of times, the deliveries of the batch's group. The group holds an event
// once, and only one that the batch sent (batchEvent.acknowledgedAt), so as many timed as sent with none left
// out is every event of the line, and nothing less gives it a maximum.
func (b batchResult) commitToAck(times events.GroupTimes) []any {
	var line []any
	if times.Timed == b.sent && len(times.Unstamped) == 0 && len(times.BeforeCommit) == 0 {
		line = append(line, "max_commit_to_ack_ms", float64(times.Slowest)/float64(time.Millisecond), "max_commit_to_ack_id", times.SlowestID)
	}
	line = append(line, "commit_to_ack_sent_stamped", times.Timed)
	if len(times.Unstamped) > 0 {
		line = append(line, "commit_to_ack_unstamped", len(times.Unstamped), "commit_to_ack_unstamped_ids", times.Unstamped)
	}
	if len(times.BeforeCommit) > 0 {
		line = append(line, "commit_to_ack_before_commit_ids", times.BeforeCommit)
	}
	return line
}
