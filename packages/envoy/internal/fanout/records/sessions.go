package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
)

// ErrNotCompared says that the session records came back from a backup, or are new, and that the read service has
// not compared the session's list with the log since.
var ErrNotCompared = errors.New("records: the record of a session's list is not compared with the log yet")

// Sessions reads what the session records say of one session (slice.Records).
type Sessions struct {
	open      func() (*stores.Store, error)
	mailboxes look.Ancestry
}

// NewSessions reads nothing. open gives a store for one call, on the servers of the session records. mailboxes is
// the ancestry of the mailboxes that the slice was taken with.
func NewSessions(open func() (*stores.Store, error), mailboxes look.Ancestry) *Sessions {
	return &Sessions{open: open, mailboxes: mailboxes}
}

// Recorded implements slice.Records. A session without a record has handled nothing. Places from before the records
// came back count too, since they can only be too low.
func (s *Sessions) Recorded(ctx context.Context, session string) (slice.Recorded, error) {
	store, err := s.open()
	if err != nil {
		return slice.Recorded{}, err
	}
	at, held, err := store.ReadListCopy(ctx, session)
	switch {
	case err != nil:
		return slice.Recorded{}, fmt.Errorf("records: the list of %s: %w", session, err)
	case at.Value.Data == nil:
		err = hasNoList(ctx, store, session, at.StoreID)
	case held.RecordsID != at.StoreID:
		err = ErrNotCompared
	}
	if err != nil {
		return slice.Recorded{}, err
	}
	var recorded slice.Recorded
	if held.Newest != nil {
		newest, err := finished(session, held.Newest, held.Before, at.Value.StoredAt.UnixMilli())
		if err != nil {
			return slice.Recorded{}, fmt.Errorf("records: the list of %s: %w", session, err)
		}
		recorded.Newest = &newest.Entry
	}
	recorded.Place, recorded.OthersPlace, err = s.handled(ctx, store, session)
	return recorded, err
}

// hasNoList looks for the record once more at its end, since the comparison can have written it meanwhile.
func hasNoList(ctx context.Context, store *stores.Store, session, recordsID string) error {
	duty, lists, err := store.ReadDuty(ctx, stores.DutyLists)
	if err != nil {
		return fmt.Errorf("records: the comparison of the lists: %w", err)
	}
	compared := false
	for _, of := range []json.RawMessage{lists.DoneFor, lists.UncopiedFor} {
		stated, err := stores.DecodeCompared(of)
		if err != nil {
			return fmt.Errorf("records: the comparison of the lists: %w", err)
		}
		compared = compared || stated != nil && stated.RecordsID == recordsID
	}
	if !compared || duty.StoreID != recordsID || slices.Contains(lists.Open, session) {
		return ErrNotCompared
	}
	again, _, err := store.ReadListCopyAgain(ctx, session)
	if err == nil && again.Value.Data != nil {
		err = ErrNotCompared
	}
	return err
}

func (s *Sessions) handled(ctx context.Context, store *stores.Store, session string) (own, others uint64, err error) {
	at, held, err := store.ReadSession(ctx, session)
	if err != nil {
		return 0, 0, fmt.Errorf("records: the record of %s: %w", session, err)
	}
	if at.Value.Data == nil {
		return 0, 0, nil
	}
	var successors stores.CopyPosition
	if held.OthersPlace != nil {
		if err := json.Unmarshal(held.OthersPlace, &successors); err != nil {
			return 0, 0, fmt.Errorf("records: the place of the successors of %s: %w", session, err)
		}
	}
	of, _ := look.ParseIdentity(held.MailboxID)
	through, known := s.mailboxes.Bound(of)
	if !known {
		return 0, 0, nil
	}
	return min(held.Place.Seq, through), min(successors.Seq, through), nil
}

var _ slice.Records = (*Sessions)(nil)
