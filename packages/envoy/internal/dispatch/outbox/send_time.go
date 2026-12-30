package outbox

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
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
	if forward := s.dest.forward; forward != nil && forward.service != nil {
		answered := forward.service.answered.Load()
		if answered != nil && (answered.Outcome == rolesend.Delivered || answered.Outcome == rolesend.Stored) {
			return answered.at
		}
		return time.Time{}
	}
	if s.busAnswer == nil {
		return s.relayedAt
	}
	return window.AcknowledgedAt(s.busAnswer)
}

// An unknown answer time can be later than every known one, so it rules out an event maximum.
func (e *batchEvent) acknowledgedAt(window bus.Sender) (last time.Time, known bool) {
	if e.missingIntentAnswer() {
		return time.Time{}, false
	}
	for _, send := range e.sends {
		if send.state == reached && errors.Is(send.err, errIntentSettledUnsent) {
			return time.Time{}, false
		}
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

// A relay that sent nothing, a skipped copy and a skipped role do not prove that no message was ever needed:
// another sender can have sent it.
func (e *batchEvent) acknowledgementsComplete() bool {
	for _, send := range e.sends {
		if send.state != reached || !send.sent() {
			return false
		}
		if send.dest.intent != nil {
			switch send.relayedState {
			case model.IntentSent, model.IntentQueued, model.IntentKept:
			default:
				return false
			}
		}
	}
	return true
}

func (e *batchEvent) neededNoAnswer() bool {
	return !e.missingIntentAnswer() && len(e.sends) == 0 && len(e.destinationsOf) == 0 && len(e.delivered) == 0 &&
		len(e.refused) == 0 && len(e.directRefusals) == 0
}

// The intent of a finding's notice hangs on the event of the report that it answers, and the batch reads no
// intents for that event, so its type alone rules out a known answer.
func (e *batchEvent) missingIntentAnswer() bool {
	return e.omittedIntents || e.event.Type == report.Event || e.owner == "" && (carriesMentionIntents(e.event) ||
		(e.event.Type == "message.created" || e.event.Type == "message.answered") && payloadString(e.event.Payload, "target") != "")
}

func (e *batchEvent) refusedSomewhere() bool {
	return len(e.refused) > 0 || len(e.directRefusals) > 0 ||
		slices.ContainsFunc(e.sends, func(s *chainSend) bool { return s.state == refused })
}

func (d Deps) observePublished(settled []*batchEvent, closed []int64, window bus.Sender, acknowledged *events.DeliveryGroup) (noSend []int64) {
	if acknowledged == nil {
		return nil
	}
	for _, event := range settled {
		if !slices.Contains(closed, event.event.ID) {
			continue
		}
		at, known := event.acknowledgedAt(window)
		switch {
		case !known:
			d.Broker.Delivery().Untimed(events.DeliveredBus, events.UntimedNoBusAnswer)
			if event.neededNoAnswer() {
				noSend = append(noSend, event.event.ID)
			}
		case event.refusedSomewhere() || !event.acknowledgementsComplete():
			d.Broker.Delivery().Delivered(events.DeliveredBus, event.event.ID, event.event.CreatedAt, time.Time{}, at)
		default:
			acknowledged.Delivered(events.DeliveredBus, event.event.ID, event.event.CreatedAt, time.Time{}, at)
		}
	}
	return noSend
}

const sentBatchMessage = "dispatch outbox: sent batch"

func (b batchResult) sentLine(instance uuid.UUID) []any {
	var firstID, lastID int64
	for i, id := range b.closed {
		if i == 0 || id < firstID {
			firstID = id
		}
		lastID = max(lastID, id)
	}
	return []any{"instance", instance, "sent", b.sent, "published", len(b.closed),
		"first_id", firstID, "last_id", lastID, "started", b.started}
}

// commitToAck is what the line says of times, the deliveries of the batch's group. Its maximum covers
// timed_ids alone. Each closed event is in one of the four id fields, and one that nothing accounts for is in
// unacked_ids, so a hole in the measurement is never read as an event that needed no answer.
func (b batchResult) commitToAck(times events.GroupTimes) []any {
	var line []any
	if times.Timed > 0 {
		line = append(line, "max_commit_to_ack_ms", milliseconds(times.Slowest), "max_commit_to_ack_id", times.SlowestID)
	}
	line = append(line, "commit_to_ack_sent_stamped", times.Timed)
	if len(times.Unstamped) > 0 {
		line = append(line, "commit_to_ack_unstamped", len(times.Unstamped), "commit_to_ack_unstamped_ids", times.Unstamped)
	}
	if len(times.BeforeCommit) > 0 {
		line = append(line, "commit_to_ack_before_commit_ids", idRanges(times.BeforeCommit),
			"commit_to_ack_before_commit_gap_ms", milliseconds(times.BeforeCommitGap))
	}
	unstamped := slices.Concat(times.Unstamped, times.BeforeCommit)
	accounted := slices.Concat(times.TimedIDs, unstamped, b.noSend)
	unacked := slices.DeleteFunc(slices.Clone(b.closed), func(id int64) bool { return slices.Contains(accounted, id) })
	for _, field := range []struct {
		name string
		ids  []int64
	}{
		{"timed_ids", times.TimedIDs}, {"unstamped_ids", unstamped}, {"no_send_ids", b.noSend}, {"unacked_ids", unacked},
	} {
		if len(field.ids) > 0 {
			line = append(line, field.name, idRanges(field.ids))
		}
	}
	return line
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func idRanges(ids []int64) string {
	sorted := slices.Sorted(slices.Values(ids))
	var ranges []byte
	for first := 0; first < len(sorted); {
		last := first
		for last+1 < len(sorted) && sorted[last+1] == sorted[last]+1 {
			last++
		}
		if first > 0 {
			ranges = append(ranges, ',')
		}
		ranges = strconv.AppendInt(ranges, sorted[first], 10)
		if last > first {
			ranges = strconv.AppendInt(append(ranges, '-'), sorted[last], 10)
		}
		first = last + 1
	}
	return string(ranges)
}
