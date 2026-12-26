package generation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type moveRecovery struct {
	driver  *Driver
	attempt uint64
	basis   rolelease.RecoveryBasis
	keys    rolelease.Listing
	copies  []rolelease.MailboxCopy
	notices []rolelease.MailboxCopy
	roles   []string
	through uint64
	bound   uint64
	ended   bool
}

func (d *Driver) recovery(ctx context.Context, attempt uint64, copy rolelease.GenerationCopy, movingAck uint64) (*moveRecovery, error) {
	if err := d.active(ctx, attempt); err != nil {
		return nil, err
	}
	info, err := d.mailbox.Info(ctx)
	if err != nil {
		return nil, err
	}
	basis, err := rolelease.CaptureRecovery(copy.Body.Generation, info, copy.Body.RecoveryID != rolelease.BootstrapRecoveryID, d.clock.Now())
	if err != nil {
		return nil, err
	}
	r := &moveRecovery{driver: d, attempt: attempt, basis: basis, bound: movingAck}
	if err := r.scan(ctx); err != nil {
		return nil, err
	}
	listing, err := d.list(ctx, movingAck)
	if err != nil {
		return nil, err
	}
	plan, err := rolelease.MoveCopy(copy, movingAck, listing, basis.Start)
	if err != nil {
		return nil, err
	}
	plan, err = rolelease.ReconcileCopy(plan, basis, r.copies)
	if err != nil {
		return nil, err
	}
	for _, batch := range plan.Batches {
		ack, err := d.apply(ctx, attempt, batch)
		if err != nil {
			return nil, err
		}
		r.bound = max(r.bound, ack)
	}
	if len(plan.Batches) != 0 {
		listing, err = d.list(ctx, r.bound)
		if err != nil {
			return nil, err
		}
	}
	r.keys = listing
	if err := r.findRoles(); err != nil {
		return nil, err
	}
	if r.ended {
		r.notices, err = readNotices(ctx, d.notifications)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *moveRecovery) findRoles() error {
	roles := make(map[string]bool)
	for _, entry := range r.keys.Entries {
		if entry.Deleted {
			continue
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return err
		}
		switch info.Kind {
		case rolelease.KindLease:
			if info.Generation == r.basis.Generation {
				roles[info.Role] = true
			}
		case rolelease.KindAdmission:
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return err
			}
			if record.Send != nil {
				roles[record.Send.Role] = true
				r.ended = r.ended || record.Send.State == rolelease.SendEnded
			}
		}
	}
	for _, copy := range r.copies {
		if copy.Sequence > r.basis.Tail || isMarker(copy) {
			continue
		}
		_, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return &rolelease.RecoveryRefusal{Sequence: copy.Sequence, Err: err}
		}
		roles[wrapper.Role] = true
	}
	r.roles = make([]string, 0, len(roles))
	for role := range roles {
		r.roles = append(r.roles, role)
	}
	slices.Sort(r.roles)
	return nil
}

func (r *moveRecovery) run(ctx context.Context) error {
	for _, role := range r.roles {
		for {
			if err := r.driver.active(ctx, r.attempt); err != nil {
				return err
			}
			if err := r.scan(ctx); err != nil {
				return err
			}
			in, err := r.input(ctx, role)
			if err != nil {
				return err
			}
			step, err := rolelease.DecideRecovery(in)
			if err != nil {
				return err
			}
			if step.Action == rolelease.RecoverReady {
				break
			}
			switch {
			case step.Write != nil:
				ack, err := r.driver.apply(ctx, r.attempt, *step.Write)
				if err != nil {
					return err
				}
				r.bound = max(r.bound, ack)
				r.keys, err = r.driver.list(ctx, r.bound)
				if err != nil {
					return err
				}
			case step.Publish != nil:
				if err := r.driver.active(ctx, r.attempt); err != nil {
					return err
				}
				ack, err := r.driver.mailbox.Publish(ctx, *step.Publish)
				if err != nil {
					return err
				}
				copy, err := r.driver.mailbox.Get(ctx, ack.Sequence)
				if err != nil {
					return err
				}
				if copy.StreamID != r.basis.StreamID || copy.Subject != step.Publish.Subject || copy.MsgID != step.Publish.MsgID {
					return fmt.Errorf("generation: %w: the recovery publication acknowledgement names a different copy", rolelease.ErrRecoveryRefused)
				}
			default:
				return fmt.Errorf("generation: recovery step %q has no pre-complete operation", step.Action)
			}
		}
	}
	return r.driver.active(ctx, r.attempt)
}

func (r *moveRecovery) input(ctx context.Context, role string) (rolelease.RecoveryInput, error) {
	key, err := rolelease.LeaseKey(r.basis.Generation, role)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	read := rolelease.LeaseRead{Key: key}
	for _, entry := range r.keys.Entries {
		if entry.Key == key {
			read.Found, read.Entry = true, entry
			break
		}
	}
	if !read.Found {
		read.Absent, err = r.driver.store.Absent(ctx, key)
		if err != nil {
			return rolelease.RecoveryInput{}, err
		}
	}
	return rolelease.RecoveryInput{Basis: r.basis, Role: role, Lease: read, Keys: r.keys, Copies: r.copies, Notices: r.notices}, nil
}

func (r *moveRecovery) scan(ctx context.Context) error {
	info, err := r.driver.mailbox.Info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID != r.basis.StreamID || info.LastSequence < r.through {
		return fmt.Errorf("generation: %w: mailbox history changed during recovery", rolelease.ErrRecoveryRefused)
	}
	first := max(info.FirstSequence, r.through+1)
	for sequence := first; sequence <= info.LastSequence; sequence++ {
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return err
		}
		copy, err := r.driver.mailbox.Get(ctx, sequence)
		if errors.Is(err, rolelease.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if copy.StreamID != info.StreamID || copy.Sequence != sequence {
			return fmt.Errorf("generation: %w: mailbox scan answered a different history or sequence", rolelease.ErrRecoveryRefused)
		}
		if strings.HasPrefix(copy.Subject, native.RoleMailboxPrefix) {
			r.copies = append(r.copies, copy)
		}
	}
	r.through = info.LastSequence
	return nil
}

func readNotices(ctx context.Context, mailbox rolelease.Mailbox) ([]rolelease.MailboxCopy, error) {
	info, err := mailbox.Info(ctx)
	if err != nil {
		return nil, err
	}
	var notices []rolelease.MailboxCopy
	for sequence := info.FirstSequence; sequence <= info.LastSequence; sequence++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		copy, err := mailbox.Get(ctx, sequence)
		if errors.Is(err, rolelease.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if copy.StreamID != info.StreamID || copy.Sequence != sequence {
			return nil, fmt.Errorf("generation: %w: notification history changed during recovery", rolelease.ErrRecoveryRefused)
		}
		if strings.HasPrefix(copy.MsgID, strings.TrimSuffix(rolelease.NoticeMsgID("", ""), ":")) {
			notices = append(notices, copy)
		}
	}
	return notices, nil
}

func isMarker(copy rolelease.MailboxCopy) bool {
	return slices.ContainsFunc(copy.Headers, func(header native.HeaderField) bool { return header.Name == native.HeaderMarker })
}
