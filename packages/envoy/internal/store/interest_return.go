package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

// TakeReturn puts the topics of a session that has come back from the new path into its row, in place of those
// that the row holds from before, and does so once for the stay with the number stay. The row keeps the
// notice lane of each controller role that the session holds. A session that has no row gets a stopped one, which
// its next registration merges into. before says whether the session's row has had them already: a row that is gone
// since had nothing to keep, so the session follows none of them any more. It is asked where there is no row, and
// nothing is written where it has no answer.
func (r *Registry) TakeReturn(ctx context.Context, sessionID string, stay uint64, topics []string, before func() (bool, error), sent kvchunk.Sent) (Interest, error) {
	for range interestWriteAttempts {
		cur, revision, err := r.getLatest(ctx, sessionID, readLeader)
		none := errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest)
		switch {
		case err == nil && cur.Stay == stay:
			return cur.Interest, nil
		case err != nil && !none:
			return Interest{}, err
		}
		taken := topics
		if errors.Is(err, nats.ErrKeyNotFound) {
			had, err := before()
			if err != nil {
				return Interest{}, err
			}
			if had {
				taken = nil
			}
		}
		row := cur.Interest
		if none {
			row = Interest{Stopped: true}
		}
		row.SessionID, row.Stay, row.UpdatedAt = sessionID, stay, r.now().UnixMilli()
		lanes := slices.DeleteFunc(slices.Clone(cur.Topics), func(topic string) bool {
			_, lane := bus.ControllerNoticeRole(topic)
			return !lane
		})
		roles, err := r.controllerLaneRoles(ctx, sessionID, lanes)
		if err != nil {
			return Interest{}, err
		}
		row.Topics = MergedTopics(sessionID, roles, lanes, append([]string{contracts.LegacyAgentSubject(sessionID)}, taken...))
		if row.Stopped {
			row.Topics = keptTopics(sessionID, row.Topics)
		}
		buf, err := encodeInterest(row)
		if err != nil {
			return Interest{}, err
		}
		written, epoch, err := r.putInterestAt(ctx, sessionID, row, buf, revision, cur.layout, sent)
		if err != nil {
			return Interest{}, err
		}
		if written.Stored {
			r.recordInterest(storedRow{Interest: row, layout: written.Layout}, written.Revision, epoch, nil)
			return row, nil
		}
	}
	return Interest{}, fmt.Errorf("take the topics of %s over from the record of its moves: %w after %d attempts", sessionID, ErrInterestPlanConflict, interestWriteAttempts)
}
