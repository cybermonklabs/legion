package generation

import (
	"bytes"
	"context"
	"encoding/json"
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
	checked int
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
			if err := r.validateMarkers(in); err != nil {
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
				if err := r.publishGap(ctx, *step.Publish); err != nil {
					return err
				}
			default:
				return fmt.Errorf("generation: recovery step %q has no pre-complete operation", step.Action)
			}
		}
	}
	return r.driver.active(ctx, r.attempt)
}

func (r *moveRecovery) publishGap(ctx context.Context, template rolelease.Publish) error {
	for {
		predecessor, existing, err := r.subjectPredecessor(ctx, template.Subject, template.MsgID)
		if err != nil {
			return err
		}
		publish, err := rolelease.BindRoleGapPredecessor(template, predecessor)
		if err != nil {
			return err
		}
		if existing != nil {
			ack := rolelease.Published{StreamID: existing.StreamID, Sequence: existing.Sequence, Duplicate: true}
			if !storedGap(publish, *existing, ack) {
				return fmt.Errorf("generation: %w: the existing recovery marker differs from its publication", rolelease.ErrRecoveryRefused)
			}
			return r.verifyGapPredecessor(ctx, *existing)
		}
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return err
		}
		ack, err := r.driver.mailbox.Publish(ctx, publish)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		if err != nil {
			return err
		}
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return err
		}
		if ack.StreamID != r.basis.StreamID || ack.Sequence == 0 || ack.Sequence > rolelease.MaxCounter {
			return fmt.Errorf("generation: %w: the recovery publication acknowledgement names a different history or invalid sequence", rolelease.ErrRecoveryRefused)
		}
		stored, err := r.driver.mailbox.Get(ctx, ack.Sequence)
		if err != nil {
			return err
		}
		if !storedGap(publish, stored, ack) {
			return fmt.Errorf("generation: %w: the recovery publication acknowledgement does not name its stored marker", rolelease.ErrRecoveryRefused)
		}
		if err := r.verifyGapPredecessor(ctx, stored); err != nil {
			return err
		}
		info, err := r.driver.mailbox.Info(ctx)
		if err != nil {
			return err
		}
		if info.StreamID != r.basis.StreamID || info.LastSequence < max(r.through, ack.Sequence) {
			return fmt.Errorf("generation: %w: mailbox history changed while verifying the recovery marker", rolelease.ErrRecoveryRefused)
		}
		return r.driver.active(ctx, r.attempt)
	}
}

func (r *moveRecovery) verifyGapPredecessor(ctx context.Context, stored rolelease.MailboxCopy) error {
	var predecessor uint64
	for {
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return err
		}
		copies, err := r.driver.mailbox.Copies(ctx, stored.Subject, predecessor, 128)
		if err != nil {
			return err
		}
		if len(copies) == 0 || len(copies) > 128 {
			return fmt.Errorf("generation: %w: the stored recovery marker is absent from its subject history", rolelease.ErrRecoveryRefused)
		}
		for _, copy := range copies {
			if copy.StreamID != r.basis.StreamID || copy.Subject != stored.Subject || copy.Sequence <= predecessor || copy.Sequence > stored.Sequence {
				return fmt.Errorf("generation: %w: the stored recovery marker has inconsistent subject history", rolelease.ErrRecoveryRefused)
			}
			if copy.Sequence == stored.Sequence {
				claimed, valid := native.ParseSequence(gapHeader(stored, native.HeaderRolePredecessor))
				if !valid || claimed < predecessor || copy.MsgID != stored.MsgID || !bytes.Equal(copy.Body, stored.Body) {
					return fmt.Errorf("generation: %w: the stored recovery marker does not follow its subject predecessor", rolelease.ErrRecoveryRefused)
				}
				return r.driver.active(ctx, r.attempt)
			}
			predecessor = copy.Sequence
		}
	}
}

func (r *moveRecovery) subjectPredecessor(ctx context.Context, subject, msgID string) (uint64, *rolelease.MailboxCopy, error) {
	for {
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return 0, nil, err
		}
		before, err := r.driver.mailbox.Info(ctx)
		if err != nil {
			return 0, nil, err
		}
		if before.StreamID != r.basis.StreamID || before.LastSequence < r.through || before.LastSequence > rolelease.MaxCounter || before.FirstSequence == 0 && before.LastSequence != 0 || before.FirstSequence > before.LastSequence+1 {
			return 0, nil, fmt.Errorf("generation: %w: mailbox history changed before binding the recovery marker", rolelease.ErrRecoveryRefused)
		}
		var predecessor uint64
		var existing *rolelease.MailboxCopy
		for {
			if err := r.driver.active(ctx, r.attempt); err != nil {
				return 0, nil, err
			}
			const pageSize = 128
			copies, err := r.driver.mailbox.Copies(ctx, subject, predecessor, pageSize)
			if err != nil {
				return 0, nil, err
			}
			if len(copies) > pageSize {
				return 0, nil, fmt.Errorf("generation: %w: mailbox subject read exceeded its page bound", rolelease.ErrRecoveryRefused)
			}
			for _, copy := range copies {
				if copy.StreamID != before.StreamID || copy.Subject != subject || copy.Sequence <= predecessor || copy.Sequence > rolelease.MaxCounter {
					return 0, nil, fmt.Errorf("generation: %w: mailbox subject read answered a different history, subject or sequence", rolelease.ErrRecoveryRefused)
				}
				predecessor = copy.Sequence
				if copy.MsgID == msgID {
					if existing != nil {
						return 0, nil, fmt.Errorf("generation: %w: more than one recovery marker has the same identity", rolelease.ErrRecoveryRefused)
					}
					existing = &copy
				}
			}
			if len(copies) == 0 {
				break
			}
		}
		if err := r.driver.active(ctx, r.attempt); err != nil {
			return 0, nil, err
		}
		after, err := r.driver.mailbox.Info(ctx)
		if err != nil {
			return 0, nil, err
		}
		if after.StreamID != before.StreamID || after.LastSequence < before.LastSequence {
			return 0, nil, fmt.Errorf("generation: %w: mailbox history changed while binding the recovery marker", rolelease.ErrRecoveryRefused)
		}
		if after != before {
			continue
		}
		if predecessor > after.LastSequence {
			return 0, nil, fmt.Errorf("generation: %w: the recovery marker predecessor exceeds the mailbox tail", rolelease.ErrRecoveryRefused)
		}
		return predecessor, existing, r.driver.active(ctx, r.attempt)
	}
}

func storedGap(publish rolelease.Publish, stored rolelease.MailboxCopy, ack rolelease.Published) bool {
	if stored.StreamID != ack.StreamID || stored.Sequence != ack.Sequence || !rolelease.StoredAs(publish, stored) {
		return false
	}
	if !bytes.Equal(stored.Body, publish.Body) && (!ack.Duplicate || !scalarGapBody(publish.Body) || !scalarGapBody(stored.Body)) {
		return false
	}
	var predecessor, condition string
	for _, field := range stored.Headers {
		if !slices.ContainsFunc(publish.Headers, func(expected native.HeaderField) bool { return expected.Name == field.Name }) {
			return false
		}
	}
	for _, field := range publish.Headers {
		var value string
		count := 0
		for _, actual := range stored.Headers {
			if actual.Name == field.Name {
				count++
				value = actual.Value
			}
		}
		if count != 1 && !(count == 0 && field.Name == native.HeaderNatsExpectedLastSubjectSequence) {
			return false
		}
		switch field.Name {
		case native.HeaderRolePredecessor:
			predecessor = value
		case native.HeaderNatsExpectedLastSubjectSequence:
			condition = value
		default:
			if value != field.Value {
				return false
			}
		}
	}
	sequence, valid := native.ParseSequence(predecessor)
	return valid && (condition == "" || predecessor == condition) && sequence < stored.Sequence &&
		(ack.Duplicate || publish.ExpectLastSubjectSequence != nil && sequence == *publish.ExpectLastSubjectSequence)
}

func scalarGapBody(body []byte) bool {
	const prefix = `{"nonce":"`
	const suffix = `"}`
	if len(body) != len(prefix)+32+len(suffix) || !bytes.HasPrefix(body, []byte(prefix)) || !bytes.HasSuffix(body, []byte(suffix)) {
		return false
	}
	for _, c := range body[len(prefix) : len(prefix)+32] {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}

func gapHeader(copy rolelease.MailboxCopy, name string) string {
	value := ""
	count := 0
	for _, field := range copy.Headers {
		if field.Name == name {
			count++
			value = field.Value
		}
	}
	if count > 1 {
		return ""
	}
	return value
}

func (r *moveRecovery) validateMarkers(in rolelease.RecoveryInput) error {
	for _, copy := range in.Copies[r.checked:] {
		if !strings.HasPrefix(copy.MsgID, "role-gap:") {
			continue
		}
		if gapHeader(copy, native.HeaderMailboxStreamID) != r.basis.StreamID {
			continue
		}
		refuse := func() error {
			return &rolelease.RecoveryRefusal{Sequence: copy.Sequence, Err: errors.New("the stored recovery marker has inconsistent body, binding or coverage")}
		}
		for i, field := range copy.Headers {
			for _, prior := range copy.Headers[:i] {
				if prior.Name == field.Name {
					return refuse()
				}
			}
		}
		predecessor := gapHeader(copy, native.HeaderRolePredecessor)
		sequence, valid := native.ParseSequence(predecessor)
		if copy.StreamID != r.basis.StreamID || gapHeader(copy, native.HeaderNatsMsgID) != copy.MsgID ||
			gapHeader(copy, native.HeaderMarker) != native.MarkerGap || !valid || sequence >= copy.Sequence {
			return refuse()
		}
		if condition := gapHeader(copy, native.HeaderNatsExpectedLastSubjectSequence); condition != "" && predecessor != condition {
			return refuse()
		}
		for _, prior := range in.Copies {
			if prior.Subject == copy.Subject && prior.Sequence > sequence && prior.Sequence < copy.Sequence {
				return refuse()
			}
		}
		kind := gapHeader(copy, native.HeaderGapKind)
		switch kind {
		case native.GapKindLost:
			if gapHeader(copy, native.HeaderGapSeq) != "" || gapHeader(copy, native.HeaderGapFrom) != "" || gapHeader(copy, native.HeaderGapThrough) != "" {
				return refuse()
			}
		case native.GapKindExpired:
			covered, valid := native.ParseSequence(gapHeader(copy, native.HeaderGapSeq))
			if !valid || covered == 0 || covered > rolelease.MaxCounter || gapHeader(copy, native.HeaderGapFrom) != "" || gapHeader(copy, native.HeaderGapThrough) != "" {
				return refuse()
			}
		default:
			return refuse()
		}
		var body struct {
			Nonce    string  `json:"nonce"`
			RangeID  string  `json:"range_id"`
			StreamID string  `json:"stream_id"`
			From     *uint64 `json:"from"`
			Through  *uint64 `json:"through"`
			Tail     *uint64 `json:"recovered_tail"`
		}
		if json.Unmarshal(copy.Body, &body) != nil {
			return refuse()
		}
		if body.RangeID != "" {
			if kind != native.GapKindLost || body.Nonce != "" || !native.ValidStreamID(body.StreamID) || body.From == nil || body.Through == nil || body.Tail == nil ||
				*body.From >= *body.Through || *body.Through > rolelease.MaxCounter || *body.Tail >= copy.Sequence ||
				copy.MsgID != "role-gap:"+body.RangeID+":"+r.basis.StreamID {
				return refuse()
			}
			want, err := native.GapRangeDigest(copy.Subject, body.StreamID, *body.From, *body.Through)
			if err != nil || want != body.RangeID {
				return refuse()
			}
		} else if !scalarGapBody(copy.Body) || body.StreamID != "" || body.From != nil || body.Through != nil || body.Tail != nil {
			return refuse()
		}
		if body.RangeID == "" {
			digest, err := native.ParsePublicationDigest(gapHeader(copy, native.HeaderPublicationDigest))
			if err != nil {
				return refuse()
			}
			if copy.MsgID != rolelease.MarkerMsgID(digest, rolelease.NoticeLost) && copy.MsgID != rolelease.MarkerMsgID(digest, rolelease.NoticeExpired) {
				return refuse()
			}
		}
	}
	r.checked = len(in.Copies)
	return nil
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
