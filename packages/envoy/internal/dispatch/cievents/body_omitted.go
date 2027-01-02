package cievents

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
)

const insertBodyOmitted = `insert into ci_event_parked
		(stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
	values ($1, $2, $3, $4, $5, $6, $7, $8)
	on conflict (stream_epoch, stream_seq) do update set reason = excluded.reason, error = ''
		where ci_event_parked.reason in ($9, $10)`

// bodyOmitted is the write that records msg, a workflow_run or workflow_job copy on the CI copy
// stream whose body the listener left out (a marker), as a ci_event_parked row of reason
// body_omitted, with the envelope as its payload, as parkOn stores one. The marker's step returns
// it from decide, so the handler still applies the marker, and its effect is claimed and its
// receipt covered (ci_receipt_uncovered) as before: a park alone would leave the receipt to the
// overdue repair, which reads GitHub. The replayer reads only no_handler and lock_conflict rows, so
// it neither replays nor deletes the record. A replayed marker finds its parked row under the same
// stream position and turns it into the record, which deleteParked then keeps. A marker of another
// stream, or a read answer, has no write: the hosted CI facts judge only the copy stream's coverage.
func bodyOmitted(msg Message) ([]write, error) {
	if msg.Repair != nil || msg.StreamEpoch <= 0 || msg.StreamSeq == 0 || !strings.HasPrefix(msg.Subject, cievidence.CopiesSubjectPrefix) {
		return nil, nil
	}
	payload, err := json.Marshal(msg.Envelope)
	if err != nil {
		return nil, fmt.Errorf("cievents: encode the marker at %d:%d: %w", msg.StreamEpoch, msg.StreamSeq, err)
	}
	return []write{{what: fmt.Sprintf("record the left-out body at %d:%d", msg.StreamEpoch, msg.StreamSeq), sql: insertBodyOmitted,
		args: []any{msg.StreamEpoch, int64(msg.StreamSeq), storable(msg.Kind), storable(msg.Subject), storable(msg.ID),
			ParkedBodyOmitted, storable(string(payload)), msg.PublishedAt, ParkedNoHandler, ParkedLockConflict}}}, nil
}
