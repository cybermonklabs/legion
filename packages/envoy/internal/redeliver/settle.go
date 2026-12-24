package redeliver

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// Settle closes hook's open record of the delivery guid in kv as delivered, with settled_by
// "event" (settledByEvent), and answers whether it wrote it. The listener calls it for each
// delivery its GitHub route answered 2xx: GitHub sends a redelivery under the original delivery's
// GUID, and the route's 2xx is the OK attempt a sweep would otherwise read back from GitHub's
// listing of OK attempts to close the record. The write is the compare-and-set every record write
// is (writeRecord), over the revision read, read again at a conflict: a record under a live claim
// is closed too, since the redelivery the claim asked for has arrived, and the sweep that made the
// request then finds its answer's write beaten by a closed record and leaves it closed
// (recordOutcome). A GUID with no record, or a closed one, writes nothing, nor does a GUID the
// bucket cannot key. now is the caller's clock, which the record's index entry is judged by.
func Settle(kv bus.KeyValue, hook, guid string, now time.Time, logger *slog.Logger) (bool, error) {
	s := &Sweeper{Hook: hook, state: kv, Logger: logger}
	if s.keyRefusal(guid, now) != nil {
		return false, nil
	}
	for range stateWriteTries {
		current, revision, err := s.readRecord(guid)
		if err != nil {
			return false, err
		}
		if revision == 0 || !current.open() {
			return false, nil
		}
		next := current
		next.Delivered, next.SettledBy = true, settledByEvent
		_, written, err := s.writeRecord(guid, &next, revision, now)
		if err != nil {
			return false, err
		}
		if written {
			logger.Info("webhook delivery recovered: the listener accepted its redelivery",
				append(s.hookAttrs(), "guid", githubapp.ShownBody(guid), "delivery_id", current.Delivery.ID,
					"event", githubapp.ShownBody(current.Delivery.Event), "requests", current.Attempts+current.Refusals,
					"settled_by", settledByEvent)...)
			return true, nil
		}
	}
	return false, nil
}

// settledMeanwhile says whether guid's record is closed now: a write the sweep lost to a closed
// record lost to the listener's Settle, or to another sweep that read the delivery's OK answer.
func (s *Sweeper) settledMeanwhile(guid string) bool {
	current, _, err := s.readRecord(guid)
	return err == nil && current.closed()
}
