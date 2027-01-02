package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TakeReturn puts the topics of a session that has come back from the new path into its row, in place of those
// that the row holds from before, and does so once for the stay with the number stay. The row keeps the
// notice lane of each controller role that the session holds. A session that has no row gets a stopped one, which
// its next registration merges into.
//
// before says whether the session's row has had them already. It is asked where no row bears the number, and nothing
// is written where it has no answer. Where the row has had them, the row or its number is lost, and the session has
// followed and ended topics since, so no topic changes: a stored row gets its number again, and one that is gone or
// does not decode is left so, since a row in its place would say that the session follows nothing.
func (r *Registry) TakeReturn(ctx context.Context, sessionID string, stay uint64, topics []string, before func() (bool, error)) error {
	for range interestWriteAttempts {
		cur, revision, err := r.getLatest(ctx, sessionID, readLeader)
		none := errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest)
		switch {
		case err == nil && cur.Stay == stay:
			return nil
		case err != nil && !none:
			return err
		}
		had := false
		if errors.Is(err, nats.ErrKeyNotFound) {
			if had, err = before(); err != nil {
				return err
			}
		}
		if had {
			topics = nil
		}
		row := cur.Interest
		if none {
			row = Interest{Stopped: true}
		}
		row.SessionID, row.Stay = sessionID, stay
		{
			row.UpdatedAt = r.now().UnixMilli()
			lanes := slices.DeleteFunc(slices.Clone(cur.Topics), func(topic string) bool {
				_, lane := bus.ControllerNoticeRole(topic)
				return !lane
			})
			roles, err := r.controllerLaneRoles(ctx, sessionID, lanes)
			if err != nil {
				return err
			}
			row.Topics = MergedTopics(sessionID, roles, lanes, append([]string{contracts.LegacyAgentSubject(sessionID)}, topics...))
			if row.Stopped {
				row.Topics = keptTopics(sessionID, row.Topics)
			}
		}
		buf, err := encodeInterest(row)
		if err != nil {
			return err
		}
		written, epoch, err := r.putInterestAt(ctx, sessionID, row, buf, revision, cur.layout, nil)
		if err != nil {
			return err
		}
		if written.Stored {
			r.recordInterest(storedRow{Interest: row, layout: written.Layout}, written.Revision, epoch, nil)
			return nil
		}
	}
	return fmt.Errorf("take the topics of %s over from the record of its moves: %w after %d attempts", sessionID, ErrInterestPlanConflict, interestWriteAttempts)
}
