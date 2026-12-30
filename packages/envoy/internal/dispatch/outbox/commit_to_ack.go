package outbox

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func observeBusDeliveries(deps Deps, settled []*batchEvent, acked time.Time) commitToAck {
	var out commitToAck
	delivery := deps.Broker.Delivery()
	if delivery == nil {
		return out
	}
	for _, event := range settled {
		if event.outcome.state != published || len(event.outcome.reached) == 0 {
			continue
		}
		took, stamped := delivery.Delivered(events.DeliveredBus, event.event.ID, event.event.CreatedAt, acked)
		if !stamped {
			out.unstamped++
			continue
		}
		out.add(commitToAck{slowest: took, slowestID: event.event.ID, stamped: 1})
		for _, send := range event.sends {
			if send.sent() {
				out.sentStamped++
				break
			}
		}
	}
	return out
}

type commitToAck struct {
	slowest                         time.Duration
	slowestID                       int64
	stamped, unstamped, sentStamped int
}

func (a *commitToAck) add(b commitToAck) {
	if b.stamped > 0 && (a.stamped == 0 || b.slowest > a.slowest) {
		a.slowest, a.slowestID = b.slowest, b.slowestID
	}
	a.stamped += b.stamped
	a.unstamped += b.unstamped
	a.sentStamped += b.sentStamped
}

func (a commitToAck) logAttrs() []any {
	var out []any
	if a.stamped > 0 {
		out = append(out, "max_commit_to_ack_ms", float64(a.slowest)/float64(time.Millisecond), "max_commit_to_ack_id", a.slowestID,
			"commit_to_ack_sent_stamped", a.sentStamped)
	}
	if a.unstamped > 0 {
		out = append(out, "commit_to_ack_unstamped", a.unstamped)
	}
	return out
}
