package roleservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const holderWriteLimit = 5 * time.Second

var errMarkLate = errors.New("the change of the holder was marked too late to write the lease")

func (e *Engine) lease(ctx context.Context, role rolelease.Role) (rolelease.Lease, uint64, error) {
	record, err := e.stores.Leases.Read(ctx, role.Key())
	if err != nil || !record.Found {
		return rolelease.Lease{Role: role}, record.Revision, err
	}
	lease, err := rolelease.DecodeLease(role, record.Value)
	return lease, record.Revision, e.decoded(err)
}

func (e *Engine) decoded(err error) error {
	if err != nil {
		e.signals.UnreadableRecord()
	}
	return err
}

func (e *Engine) writeLease(ctx context.Context, before, next rolelease.Lease, read uint64) (bool, error) {
	value, err := rolelease.EncodeLease(next)
	if err != nil {
		return false, err
	}
	return e.changeLease(ctx, before, next, read, func(ctx context.Context) (bool, error) {
		return e.stores.Leases.Write(ctx, next.Role.Key(), value, read)
	})
}

func (e *Engine) deleteLease(ctx context.Context, before rolelease.Lease, read uint64) (bool, error) {
	return e.changeLease(ctx, before, rolelease.Lease{Role: before.Role}, read, func(ctx context.Context) (bool, error) {
		return e.stores.Leases.Delete(ctx, before.Role.Key(), read)
	})
}

func holderOf(l rolelease.Lease) string {
	if l.Holder == nil {
		return ""
	}
	return l.Holder.Session
}

type marked struct {
	role     rolelease.Role
	move     HolderMove
	sequence uint64
}

func (e *Engine) changeLease(ctx context.Context, before, next rolelease.Lease, read uint64, write func(context.Context) (bool, error)) (bool, error) {
	if holderOf(before) == holderOf(next) {
		return write(ctx)
	}
	m, err := e.mark(ctx, before, next, read)
	if err != nil || m == nil {
		return false, err
	}
	left := m.move.At.Add(holderWriteLimit).Sub(e.now())
	if left <= 0 {
		e.settleMarked(ctx, m)
		return false, errMarkLate
	}
	writeCtx, cancel := context.WithTimeout(ctx, left)
	landed, err := write(writeCtx)
	cancel()
	if err == nil && !landed {
		e.settleMarked(ctx, m)
	}
	return landed, err
}

func (e *Engine) mark(ctx context.Context, before, next rolelease.Lease, read uint64) (*marked, error) {
	role := next.Role
	last, err := e.stores.Holders.Last(ctx, role.Key())
	if err != nil {
		return nil, fmt.Errorf("read the last mark of the holder: %w", err)
	}
	record, err := e.stores.Leases.Read(ctx, role.Key())
	if err != nil || record.Revision != read {
		return nil, err
	}
	now := e.now()
	move := HolderMove{Role: role.Key(), Previous: holderOf(before), Next: holderOf(next), At: now, GiveUpAt: now.Add(holderWriteLimit + ClockLimit)}
	sequence, err := e.stores.Holders.Write(ctx, move, last.Sequence)
	switch {
	case errors.Is(err, ErrHolderMoved):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("mark the change of the holder: %w", err)
	}
	return &marked{role: role, move: move, sequence: sequence}, nil
}

func (e *Engine) settleMarked(ctx context.Context, m *marked) {
	lease, _, err := e.lease(ctx, m.role)
	if err == nil && holderOf(lease) == m.move.Next {
		return
	}
	if err == nil {
		now := e.now()
		_, err = e.stores.Holders.Write(ctx, HolderMove{Role: m.move.Role, Previous: m.move.Next, Next: holderOf(lease), At: now, GiveUpAt: now}, m.sequence)
	}
	if err != nil && !errors.Is(err, ErrHolderMoved) {
		e.logger.WarnContext(ctx, "the mark of a change of the holder that did not land stays until its writer gives up",
			"role", m.move.Role, "next", m.move.Next, "error", err)
	}
}

func (e *Engine) settleLastMark(ctx context.Context, role rolelease.Role) error {
	last, err := e.stores.Holders.Last(ctx, role.Key())
	if err != nil || last.Sequence == 0 {
		return err
	}
	lease, _, err := e.lease(ctx, role)
	if err != nil {
		return err
	}
	now := e.now()
	if holderOf(lease) == last.Next || !now.After(last.GiveUpAt) {
		return nil
	}
	_, err = e.stores.Holders.Write(ctx, HolderMove{Role: role.Key(), Previous: last.Next, Next: holderOf(lease), At: now, GiveUpAt: now}, last.Sequence)
	if errors.Is(err, ErrHolderMoved) {
		return nil
	}
	return err
}

func (e *Engine) suspendedRole(ctx context.Context, role rolelease.Role) (*rolelease.SuspendedRole, uint64, error) {
	record, err := e.stores.Links.Read(ctx, rolelease.SuspendedKey(role))
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	key, err := rolelease.DecodeSuspendedRole(role, record.Value)
	return &key, record.Revision, e.decoded(err)
}

func (e *Engine) writeLink(ctx context.Context, link rolelease.Link) (bool, error) {
	value, err := rolelease.EncodeLink(link)
	if err != nil {
		return false, err
	}
	record, err := e.stores.Links.Read(ctx, link.Key())
	if err != nil {
		return false, err
	}
	return e.stores.Links.Write(ctx, link.Key(), value, record.Revision)
}

func (e *Engine) outcome(ctx context.Context, copyID string) (*rolelease.Outcome, uint64, error) {
	record, err := e.stores.Outcomes.Read(ctx, copyID)
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	outcome, err := rolelease.DecodeOutcome(record.Value)
	return &outcome, record.Revision, e.decoded(err)
}

func (e *Engine) writeOutcome(ctx context.Context, copyID string, next rolelease.Outcome, read uint64) (bool, error) {
	value, err := rolelease.EncodeOutcome(next)
	if err != nil {
		return false, err
	}
	return e.stores.Outcomes.Write(ctx, copyID, value, read)
}
