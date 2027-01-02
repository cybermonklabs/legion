package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
)

// recordBodyOmitted records msg, a workflow_run or workflow_job copy on the CI copy stream whose body
// the listener left out (a marker), as a ci_event_parked row of reason body_omitted, with the
// envelope as its payload, as parkOn stores one. The handler still applies the marker, so its effect
// is claimed and its receipt covered (ci_receipt_uncovered) as before: a park alone would leave the
// receipt to the overdue repair, which reads GitHub. The replayer reads only no_handler and
// lock_conflict rows, so it neither replays nor deletes the record. A replayed marker finds its
// parked row under the same stream position and turns it into the record, which deleteParked then
// keeps. A marker of another stream, or a read answer, records nothing: the hosted CI facts judge
// only the copy stream's coverage.
func recordBodyOmitted(ctx context.Context, tx pgx.Tx, msg Message) error {
	if msg.Repair != nil || msg.StreamEpoch <= 0 || msg.StreamSeq == 0 || !strings.HasPrefix(msg.Subject, cievidence.CopiesSubjectPrefix) {
		return nil
	}
	payload, err := json.Marshal(msg.Envelope)
	if err != nil {
		return fmt.Errorf("cievents: encode the marker at %d:%d: %w", msg.StreamEpoch, msg.StreamSeq, err)
	}
	if _, err := tx.Exec(ctx, `insert into ci_event_parked
			(stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (stream_epoch, stream_seq) do update set reason = excluded.reason, error = ''
			where ci_event_parked.reason in ($9, $10)`,
		msg.StreamEpoch, int64(msg.StreamSeq), storable(msg.Kind), storable(msg.Subject), storable(msg.ID), ParkedBodyOmitted,
		storable(string(payload)), msg.PublishedAt, ParkedNoHandler, ParkedLockConflict); err != nil {
		return fmt.Errorf("cievents: record the left-out body at %d:%d: %w", msg.StreamEpoch, msg.StreamSeq, err)
	}
	return nil
}
