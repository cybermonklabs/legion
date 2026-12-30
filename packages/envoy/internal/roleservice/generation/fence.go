package generation

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

// StoreFence stores the fence of activationID on role's fence subject, for a move or for a recovery,
// and returns the whole read of the subject that holds it. Before each try it reads the subject and
// then the role's lease in generation, each at its leader, and it publishes only while that lease lets
// the activation fence the role, and only at the last sequence that it read. So a helper that was held
// up cannot name an activation that ended, which a commit after it would be taken for. A fence that the
// subject already holds is not stored again, and an activation that has ended is ErrActivationMismatch.
func StoreFence(ctx context.Context, notifications rolelease.Mailbox, leases rolelease.Bucket, generation uint64, role, activationID string, by rolelease.FenceWriter) (rolelease.FenceLog, error) {
	key, err := rolelease.LeaseKey(generation, role)
	if err != nil {
		return rolelease.FenceLog{}, err
	}
	for {
		log, err := readFence(ctx, notifications, role)
		if err != nil || log.Find(rolelease.TurnFence, activationID) != nil {
			return log, err
		}
		read, err := leaseAtLeader(ctx, leases, key)
		if err != nil {
			return rolelease.FenceLog{}, err
		}
		record, err := read.Record()
		if err != nil {
			return rolelease.FenceLog{}, err
		}
		decision := rolelease.DecideFence(log.Last(), &record.Lease, activationID, by)
		if !decision.Admit {
			return rolelease.FenceLog{}, fmt.Errorf("generation: %w: role %s is %s, so activation %s takes no fence", rolelease.ErrActivationMismatch, role, record.State, activationID)
		}
		fence, err := rolelease.RoleTurnWrite(log.Subject, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: activationID}, decision.ExpectLastSequence)
		if err != nil {
			return rolelease.FenceLog{}, err
		}
		if _, err := notifications.Publish(ctx, fence); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
			return rolelease.FenceLog{}, err
		}
	}
}

func readFence(ctx context.Context, notifications rolelease.Mailbox, role string) (rolelease.FenceLog, error) {
	info, err := notifications.Info(ctx)
	if err != nil {
		return rolelease.FenceLog{}, err
	}
	log := rolelease.FenceLog{Role: role, Subject: roleturn.FenceSubject(role), StreamID: info.StreamID}
	const pageSize = 128
	for after := uint64(0); ; {
		copies, err := notifications.Copies(ctx, log.Subject, after, pageSize)
		if err != nil {
			return rolelease.FenceLog{}, err
		}
		if len(copies) == 0 {
			log.Read = true
			return log, nil
		}
		for _, copy := range copies {
			if copy.StreamID != info.StreamID || copy.Subject != log.Subject || copy.Sequence <= after {
				return rolelease.FenceLog{}, fmt.Errorf("generation: %w: the read of %s answered a different history, subject or sequence", rolelease.ErrRecoveryRefused, log.Subject)
			}
			turn, err := rolelease.DecodeRoleTurn(copy.Body)
			if err != nil {
				return rolelease.FenceLog{}, fmt.Errorf("generation: %w: %s at %d: %w", rolelease.ErrRecoveryRefused, log.Subject, copy.Sequence, err)
			}
			after = copy.Sequence
			log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: copy.Sequence, StoredAt: copy.StoredAt})
		}
	}
}

func leaseAtLeader(ctx context.Context, leases rolelease.Bucket, key string) (rolelease.LeaseRead, error) {
	listing, err := leases.List(ctx, key)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	if listing.LastSequence < listing.Tail {
		return rolelease.LeaseRead{}, rolelease.ErrReadBehind
	}
	for _, entry := range listing.Entries {
		if entry.Key == key {
			return rolelease.LeaseRead{Key: key, Found: true, Entry: entry}, nil
		}
	}
	return rolelease.LeaseRead{Key: key, Absent: true, UpTo: listing.LastSequence}, nil
}

func (p *recoveryPass) readFence(ctx context.Context, role string) error {
	log, err := readFence(ctx, p.driver.notifications, role)
	if err != nil {
		return err
	}
	p.fences[role] = log
	return nil
}

func (p *recoveryPass) storeFence(ctx context.Context, role string, fence rolelease.Publish) error {
	turn, err := rolelease.DecodeRoleTurn(fence.Body)
	if err != nil {
		return err
	}
	log, err := StoreFence(ctx, p.driver.notifications, p.driver.store, p.basis.Generation, role, turn.ActivationID, rolelease.FenceRecovery)
	if errors.Is(err, rolelease.ErrActivationMismatch) {
		return passOver{err}
	}
	if err != nil {
		return err
	}
	p.fences[role] = log
	return nil
}

func (p *recoveryPass) publishOnFence(ctx context.Context, role string, publish rolelease.Publish) error {
	if _, err := p.driver.notifications.Publish(ctx, publish); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
		return err
	}
	return p.readFence(ctx, role)
}
