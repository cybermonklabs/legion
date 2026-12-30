package generation

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/roleservice/importscan"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/rolelease"
)

func (p *recoveryPass) readLanes(ctx context.Context, roles []string) error {
	captured := p.driver.clock.Now()
	info, err := p.driver.notifications.Info(ctx)
	if err != nil {
		return err
	}
	boundary := rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}
	snapshot, err := importscan.Read(ctx, p.driver.notifications, boundary.Sequence)
	if err != nil {
		return err
	}
	passed := map[uint64]bool{}
	unattributed := func(ctx context.Context, subject string, sequence uint64) {
		if !passed[sequence] {
			passed[sequence] = true
			p.driver.sources.Unattributed(ctx, subject, sequence)
		}
	}
	for _, role := range roles {
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return err
		}
		base, holders, err := p.legacyClaim(ctx, role)
		if err != nil {
			return err
		}
		census, err := importscan.Collect(ctx, snapshot, role, boundary, holders...)
		if err != nil {
			return err
		}
		candidates, err := importscan.Assemble(ctx, snapshot, role, census, unattributed)
		if err != nil {
			return err
		}
		first := boundary.Sequence + 1
		for _, kept := range census.Kept {
			first = min(first, kept.Sequence)
		}
		for _, candidate := range candidates {
			p.expect(role, evidenceSubjects(candidate.Send)...)
		}
		p.lanes[role] = rolelease.RecoveryLanes{
			Scan: rolelease.MoveScan{Complete: true, CapturedAt: captured, Upper: boundary}, ScanID: newNonce(), Pin: p.pin,
			First: first, Boundary: boundary, LegacyBase: base, Candidates: candidates,
		}
	}
	p.stages = ""
	return nil
}

func (p *recoveryPass) legacyClaim(ctx context.Context, role string) (rolelease.LegacyBase, []string, error) {
	listing, err := p.driver.sources.Claims.List(ctx, role)
	if err != nil {
		return rolelease.LegacyBase{}, nil, fmt.Errorf("generation: read the legacy claim of role %s: %w", role, err)
	}
	at := slices.IndexFunc(listing.Entries, func(entry rolelease.Entry) bool { return entry.Key == role })
	if at < 0 {
		return rolelease.LegacyBase{Revision: listing.LastSequence, Absent: true}, nil, nil
	}
	entry := listing.Entries[at]
	if entry.Deleted {
		return rolelease.LegacyBase{Revision: entry.Revision, Absent: true}, nil, nil
	}
	claim, err := store.DecodeRoleClaim(entry.Value)
	if err != nil {
		return rolelease.LegacyBase{}, nil, fmt.Errorf("generation: decode the legacy claim of role %s: %w", role, err)
	}
	holders := []string{claim.HolderSessionID}
	if claim.PreviousSessionID != "" {
		holders = append(holders, claim.PreviousSessionID)
	}
	return rolelease.LegacyBase{Revision: entry.Revision}, holders, nil
}

func (p *recoveryPass) readAction(ctx context.Context, in rolelease.RecoveryInput, key string) error {
	at := slices.IndexFunc(p.keys.Entries, func(entry rolelease.Entry) bool { return entry.Key == key })
	if at < 0 || p.keys.Entries[at].Deleted {
		return fmt.Errorf("generation: %w: the listing holds no action at %s", rolelease.ErrIncompleteEvidence, key)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, p.keys.Entries[at].Value)
	if err != nil {
		return err
	}
	if record.Send == nil {
		return fmt.Errorf("generation: %w: %s is no send", rolelease.ErrRecordState, key)
	}
	now := p.driver.clock.Now()
	found, reached, err := p.driver.sources.Action(ctx, key, *record.Send, now)
	if err != nil {
		return err
	}
	if fence := in.Fence.Last(); !found.Complete || reached.StreamID != in.Fence.StreamID || reached.Sequence < fence.Sequence {
		return fmt.Errorf("generation: %w: the evidence of %s was read to %+v, and the role's fence is at %d", rolelease.ErrIncompleteEvidence, key, reached, fence.Sequence)
	}
	lease, err := in.Lease.Record()
	if err != nil {
		return err
	}
	read := rolelease.RecoveryActionRead{Key: key, Evidence: rolelease.MoveSendEvidence{Binding: found.Binding, Copies: found.Copies}}
	if active := lease.Authority(); active != nil && active.Holder != nil {
		state, err := rolelease.HolderStateOf(ctx, *active.Holder, p.driver.sources.Presence, rolelease.MarkEvidence{}, now)
		if err != nil {
			return err
		}
		read.Holder = rolelease.SnapshotHolder(*active, state)
	}
	p.actions[in.Role] = append(p.actions[in.Role], read)
	return nil
}

func (p *recoveryPass) deleteCopy(ctx context.Context, target rolelease.StoredCopy) error {
	at := slices.IndexFunc(p.copies, func(copy rolelease.MailboxCopy) bool { return copy.Sequence == target.Sequence })
	if at < 0 {
		return fmt.Errorf("generation: %w: the pass read no copy at %d to delete", rolelease.ErrIncompleteEvidence, target.Sequence)
	}
	if err := p.driver.mailbox.Delete(ctx, p.copies[at]); err != nil && !errors.Is(err, rolelease.ErrNotFound) {
		return err
	}
	p.copies = slices.Delete(p.copies, at, at+1)
	p.stages = ""
	return nil
}
