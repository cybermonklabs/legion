package generation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

// ErrRecoveryImport ends an attempt whose recovery asks for an import of its own from a role's old
// lanes. Only a move imports, so this driver carries out no step of one.
var ErrRecoveryImport = errors.New("generation: the recovery asks for an import, which only a move makes")

type moveRecovery struct {
	driver  *Driver
	attempt uint64
	copy    rolelease.GenerationCopy
	basis   rolelease.RecoveryBasis
	bound   uint64
}

type recoveryPass struct {
	*moveRecovery
	pin       rolelease.RecoveryPin
	keys      rolelease.Listing
	keysRead  bool
	keysOf    string
	lease     rolelease.LeaseRead
	copies    []rolelease.MailboxCopy
	owners    map[uint64]string
	through   uint64
	checked   uint64
	sequences []rolelease.SequenceRead
	roles     map[string]map[string]bool
	evidence  map[string][]rolelease.MailboxCopy
	fences    map[string]rolelease.FenceLog
	lanes     map[string]rolelease.RecoveryLanes
	actions   map[string][]rolelease.RecoveryActionRead
	stages    string
}

func (r *moveRecovery) newPass(pin rolelease.RecoveryPin) *recoveryPass {
	return &recoveryPass{
		moveRecovery: r, pin: pin, owners: map[uint64]string{}, roles: map[string]map[string]bool{}, evidence: map[string][]rolelease.MailboxCopy{},
		fences: map[string]rolelease.FenceLog{}, lanes: map[string]rolelease.RecoveryLanes{}, actions: map[string][]rolelease.RecoveryActionRead{},
	}
}

type passOver struct{ err error }

func (e passOver) Error() string { return "generation: the recovery's pass is over: " + e.err.Error() }

func (e passOver) Unwrap() error { return e.err }

func endsPass(err error) error {
	if unsettled(err) || errors.Is(err, rolelease.ErrPinLost) || errors.Is(err, rolelease.ErrReadBehind) {
		return passOver{err}
	}
	return err
}

func (r *moveRecovery) run(ctx context.Context) (rolelease.Stamp, error) {
	var last error
	for {
		serving, err := r.pass(ctx)
		over, again := errors.AsType[passOver](err)
		if !again {
			if ctx.Err() != nil {
				err = errors.Join(err, last)
			}
			return serving, err
		}
		last = over
	}
}

func (r *moveRecovery) pass(ctx context.Context) (rolelease.Stamp, error) {
	read, err := r.driver.leaderStamp(ctx, r.bound)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	pin, err := rolelease.PinRecovery(r.basis, read)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	p := r.newPass(pin)
	if err := p.listKeys(ctx, ""); err != nil {
		return rolelease.Stamp{}, err
	}
	if err := p.scan(ctx); err != nil {
		return rolelease.Stamp{}, err
	}
	if err := p.census(ctx); err != nil {
		return rolelease.Stamp{}, err
	}
	if err := p.recoverRoles(ctx); err != nil {
		return rolelease.Stamp{}, err
	}
	return p.end(ctx)
}

func (r *moveRecovery) copySource(ctx context.Context) error {
	for {
		p := r.newPass(rolelease.RecoveryPin{})
		if err := p.listKeys(ctx, ""); err != nil {
			return err
		}
		plan, err := rolelease.MoveCopy(r.copy, r.bound, p.keys, r.basis)
		if err != nil || len(plan.Batches) == 0 {
			return err
		}
		if err := p.scan(ctx); err != nil {
			return err
		}
		if plan, err = rolelease.ReconcileCopy(plan, r.basis, p.copies); err != nil {
			return err
		}
		if err := r.applyPlan(ctx, plan); !unsettled(err) {
			return err
		}
	}
}

func (r *moveRecovery) applyPlan(ctx context.Context, plan rolelease.CopyPlan) error {
	for _, batch := range plan.Batches {
		applied, err := r.driver.apply(ctx, r.attempt, batch)
		if err != nil {
			return err
		}
		r.bound = max(r.bound, lastRevision(applied))
	}
	return nil
}

func (r *moveRecovery) activation(role string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "role-recovery\x00%d\x00%s\x00%s", r.basis.Generation, r.basis.RecoveryID, role))
	return hex.EncodeToString(sum[:16])
}

func (p *recoveryPass) listKeys(ctx context.Context, role string, filters ...string) error {
	p.keysRead = false
	listing, err := p.driver.list(ctx, p.bound, filters...)
	if err != nil {
		return err
	}
	p.keys, p.keysOf, p.keysRead = listing, role, true
	return nil
}

func (p *recoveryPass) census(ctx context.Context) error {
	mailboxes := map[string]bool{}
	expect := func(role, project string, subjects ...string) {
		p.expect(role, subjects...)
		claim, err := contracts.RoleClaimOf(role)
		if err != nil {
			return
		}
		if subject, err := native.RoleMailboxSubject(project, claim.Role); err == nil {
			mailboxes[subject] = true
		}
	}
	for _, entry := range p.keys.Entries {
		if entry.Deleted {
			continue
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return err
		}
		if info.Role != "" {
			p.expect(info.Role)
		}
		switch info.Kind {
		case rolelease.KindLease:
			lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
			if err != nil {
				return err
			}
			claim, err := contracts.RoleClaimOf(info.Role)
			if err != nil || lease.Active == nil {
				continue
			}
			for project := range lease.Active.Projects {
				expect(info.Role, project)
				if subject, err := native.RoleDeadLetterSubject(project, claim.Role); err == nil {
					p.expect(info.Role, subject)
				}
			}
		case rolelease.KindAdmission:
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return err
			}
			if record.Send != nil {
				expect(record.Send.Role, record.Send.Project, evidenceSubjects(*record.Send)...)
			} else {
				p.expect(record.Control.Role)
			}
		}
	}
	var markers []string
	for _, copy := range p.copies {
		if isMarker(copy) {
			markers = append(markers, copy.Subject)
			continue
		}
		envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return &rolelease.RecoveryRefusal{Sequence: copy.Sequence, Err: err}
		}
		p.owners[copy.Sequence] = wrapper.Role
		expect(wrapper.Role, wrapper.Project, evidenceSubjects(rolelease.SendRecord{
			Role: wrapper.Role, Project: wrapper.Project, SenderKind: wrapper.SenderKind, Caller: wrapper.Caller,
			Anchor: wrapper.Anchor, StatedSender: native.StatedSender(envelope), Message: string(envelope),
		})...)
	}
	for _, subject := range markers {
		if !mailboxes[subject] {
			p.expectNamed(strings.TrimPrefix(subject, native.RoleMailboxPrefix))
		}
	}
	fences, err := p.driver.notifications.Subjects(ctx, roleturn.FenceSubject(">"))
	if err != nil {
		return err
	}
	for _, subject := range fences {
		p.expectNamed(strings.TrimPrefix(subject, roleturn.FenceSubject("")))
	}
	suspended, err := p.driver.sources.Succession.List(ctx, "suspended.>")
	if err != nil {
		return err
	}
	for _, entry := range suspended.Entries {
		if !entry.Deleted {
			return fmt.Errorf("generation: %w: no codec reads the roles that %s names", rolelease.ErrIncompleteEvidence, entry.Key)
		}
	}
	return nil
}

func (p *recoveryPass) expectNamed(name string) {
	claim, err := contracts.RoleClaimOf(name)
	if err != nil {
		return
	}
	if _, err := rolelease.LeaseKey(p.basis.Generation, claim.Key); err == nil {
		p.expect(claim.Key)
	}
}

func (p *recoveryPass) expect(role string, subjects ...string) {
	if p.roles[role] == nil {
		p.roles[role] = map[string]bool{}
	}
	for _, subject := range subjects {
		p.roles[role][subject] = true
	}
}

// evidenceSubjects returns the notification subjects of send's role dead letter and sender notice,
// which must stay the ones the role service publishes them on (roleservice's pendingNoticeSubject).
// It leaves out a subject that cannot be formed, since no writer can have stored anything there.
func evidenceSubjects(send rolelease.SendRecord) []string {
	claim, err := contracts.RoleClaimOf(send.Role)
	if err != nil {
		return nil
	}
	var subjects []string
	if subject, err := native.RoleDeadLetterSubject(send.Project, claim.Role); err == nil {
		subjects = append(subjects, subject)
	}
	switch send.SenderKind {
	case rolelease.CallerDispatch:
		return append(subjects, bus.KeptExpiredSubject(send.Role))
	case rolelease.CallerDaemon:
		return append(subjects, bus.KeptDaemonSubject(send.Project, claim.Role))
	}
	if routing, ok := send.SenderRouting(""); ok && routing.SessionID != "" {
		if subject, err := bus.KeptSessionSubject(send.Project, routing.SessionID); err == nil {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

func (p *recoveryPass) recoverRoles(ctx context.Context) error {
	for waiting := slices.Sorted(maps.Keys(p.roles)); len(waiting) > 0; {
		var scans []string
		for _, role := range waiting {
			ready, err := p.recoverRole(ctx, role)
			if err != nil {
				return err
			}
			if !ready {
				scans = append(scans, role)
			}
		}
		if len(scans) > 0 {
			if err := p.readLanes(ctx, scans); err != nil {
				return err
			}
		}
		waiting = scans
	}
	return p.driver.active(ctx, p.attempt)
}

func (p *recoveryPass) recoverRole(ctx context.Context, role string) (ready bool, err error) {
	for {
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return false, err
		}
		in := p.input(role)
		if in.Read {
			if err := p.validateMarkers(); err != nil {
				return false, err
			}
		}
		step, err := rolelease.DecideRecovery(in)
		if err != nil {
			return false, endsPass(err)
		}
		switch step.Action {
		case rolelease.RecoverLanes:
			return false, nil
		case rolelease.RecoverReady:
			return true, nil
		}
		if err := p.carryOut(ctx, in, step); err != nil {
			return false, err
		}
	}
}

func (p *recoveryPass) carryOut(ctx context.Context, in rolelease.RecoveryInput, step rolelease.RecoveryStep) error {
	switch step.Action {
	case rolelease.RecoverStages:
		return p.readStages(ctx, in.Role)
	case rolelease.RecoverSequence:
		read, err := p.readSequence(ctx, step.Sequence)
		p.sequences = append(p.sequences, read)
		return err
	case rolelease.RecoverFenceRead:
		return p.readFence(ctx, in.Role)
	case rolelease.RecoverActionRead:
		return p.readAction(ctx, in, step.Key)
	case rolelease.RecoverFence:
		return p.storeFence(ctx, in.Role, *step.Publish)
	case rolelease.RecoverMark:
		return p.publishOnFence(ctx, in.Role, *step.Publish)
	case rolelease.RecoverRange, rolelease.RecoverEvidence, rolelease.RecoverRepairMarker, rolelease.RecoverLossMarker:
		starts, err := p.noticeStarts(in, step)
		if err != nil {
			return err
		}
		p.stages = ""
		return p.publishGap(ctx, *step.Publish, starts)
	case rolelease.RecoverImportCopy, rolelease.RecoverImport, rolelease.RecoverCoverage, rolelease.RecoverCommit:
		return fmt.Errorf("%w: role %s, step %s", ErrRecoveryImport, in.Role, step.Action)
	}
	switch {
	case step.Delete != nil:
		return p.deleteCopy(ctx, *step.Delete)
	case step.Write != nil:
		return p.write(ctx, *step.Write)
	}
	return fmt.Errorf("generation: recovery step %q has no operation", step.Action)
}

func (p *recoveryPass) write(ctx context.Context, batch rolelease.Batch) error {
	p.stages, p.keysRead = "", false
	applied, err := p.driver.apply(ctx, p.attempt, batch)
	if err != nil {
		return endsPass(err)
	}
	p.bound = max(p.bound, lastRevision(applied))
	p.pin, err = p.pin.Advance(batch, applied)
	return err
}

func (p *recoveryPass) end(ctx context.Context) (rolelease.Stamp, error) {
	filters := rolelease.MoveFilters(p.basis.Generation)
	listing, err := p.driver.list(ctx, p.bound, filters...)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	batch, err := rolelease.MoveComplete(p.copy, p.pin, listing)
	for {
		if err != nil {
			return rolelease.Stamp{}, endsPass(err)
		}
		if batch != nil {
			if err := p.write(ctx, *batch); err != nil {
				return rolelease.Stamp{}, err
			}
		}
		if listing, err = p.driver.list(ctx, p.bound, filters...); err != nil {
			return rolelease.Stamp{}, err
		}
		batch, err = rolelease.MoveFinish(p.copy, p.pin, listing, p.driver.clock.Now())
		if err == nil && batch == nil {
			break
		}
	}
	if listing, err = p.driver.list(ctx, p.bound, filters...); err != nil {
		return rolelease.Stamp{}, err
	}
	put, serving, err := rolelease.MoveServingStamp(p.copy, p.pin, listing, newNonce())
	if err != nil {
		return rolelease.Stamp{}, endsPass(err)
	}
	if _, err := p.driver.apply(ctx, p.attempt, put); err != nil {
		return rolelease.Stamp{}, endsPass(err)
	}
	return serving, nil
}

func newNonce() string {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

func (p *recoveryPass) copiesOf(role string) []rolelease.MailboxCopy {
	var own []rolelease.MailboxCopy
	for _, copy := range p.copies {
		if owner, named := p.owners[copy.Sequence]; !named || owner == role {
			own = append(own, copy)
		}
	}
	return own
}

func (p *recoveryPass) input(role string) rolelease.RecoveryInput {
	in := rolelease.RecoveryInput{
		Basis: p.basis, Role: role, Pin: p.pin, Read: p.stages == role, Lease: p.lease, Keys: p.keys,
		Mailbox: rolelease.StreamPosition{StreamID: p.basis.StreamID, Sequence: p.through}, Copies: p.copiesOf(role),
		Sequences: p.sequences, Activation: p.activation(role), Fence: p.fences[role], Lanes: p.lanes[role],
		Actions: p.actions[role], Now: p.driver.clock.Now(),
	}
	for subject := range p.roles[role] {
		for _, copy := range p.evidence[subject] {
			if strings.HasPrefix(subject, native.RoleDeadLetterPrefix) {
				in.DeadLetters = append(in.DeadLetters, copy)
			} else if notice, ok := SentNotice(copy); ok {
				in.Notices = append(in.Notices, notice)
			}
		}
	}
	return in
}

func (p *recoveryPass) readStages(ctx context.Context, role string) error {
	p.stages = ""
	if !p.keysRead || len(p.keys.Filters) > 0 && p.keysOf != role {
		if err := p.listKeys(ctx, role, rolelease.RecoveryFilters(p.basis.Generation, role)...); err != nil {
			return err
		}
	}
	key, err := rolelease.LeaseKey(p.basis.Generation, role)
	if err != nil {
		return err
	}
	if p.lease, err = leaseAtLeader(ctx, p.driver.store, key); err != nil {
		return err
	}
	if err := p.scan(ctx); err != nil {
		return err
	}
	if err := p.readEvidence(ctx, role); err != nil {
		return err
	}
	p.stages = role
	return nil
}

func (p *recoveryPass) noticeStarts(in rolelease.RecoveryInput, step rolelease.RecoveryStep) ([]rolelease.NoticeStart, error) {
	if step.Action == rolelease.RecoverRange {
		return []rolelease.NoticeStart{{}}, nil
	}
	lease, err := in.Lease.Record()
	if err != nil {
		return nil, err
	}
	if step.Action == rolelease.RecoverEvidence {
		active := lease.Authority()
		if active == nil {
			return nil, fmt.Errorf("generation: %w: recovery evidence marker has no active lease", rolelease.ErrRecoveryRefused)
		}
		slot := active.Projects[step.Project].Pending
		if slot == nil {
			return nil, fmt.Errorf("generation: %w: recovery evidence marker has no pending slot", rolelease.ErrRecoveryRefused)
		}
		key, err := slot.AdmissionKey(p.basis.Generation)
		if err != nil {
			return nil, err
		}
		gone := []rolelease.NoticeStart{rolelease.NoticeStartOf(in.Role, step.Project, *slot, rolelease.SendRecord{}, rolelease.ErrNotFound)}
		for _, entry := range p.keys.Entries {
			if entry.Key != key {
				continue
			}
			if entry.Deleted {
				return gone, nil
			}
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return nil, err
			}
			if record.Send == nil {
				return gone, nil
			}
			return []rolelease.NoticeStart{rolelease.NoticeStartOf(in.Role, step.Project, *slot, *record.Send, nil)}, nil
		}
		return gone, nil
	}
	digest := headerValue(step.Publish.Headers, native.HeaderPublicationDigest)
	if digest == "" {
		return nil, fmt.Errorf("generation: %w: scalar recovery marker has no publication digest", rolelease.ErrRecoveryRefused)
	}
	type latestSend struct {
		generation uint64
		deleted    bool
		idHash     string
		send       rolelease.SendRecord
	}
	byHash := make(map[string]latestSend)
	for _, entry := range p.keys.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return nil, err
		}
		if info.Kind != rolelease.KindAdmission {
			continue
		}
		if prev, ok := byHash[info.IDHash]; ok && prev.generation > info.Generation {
			continue
		}
		if entry.Deleted {
			byHash[info.IDHash] = latestSend{generation: info.Generation, deleted: true, idHash: info.IDHash}
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil {
			return nil, err
		}
		if record.Send == nil || record.Send.Role != in.Role || !rolelease.ImportRecordEffective(lease, *record.Send) {
			continue
		}
		byHash[info.IDHash] = latestSend{generation: info.Generation, idHash: info.IDHash, send: *record.Send}
	}
	var starts []rolelease.NoticeStart
	for _, item := range byHash {
		if item.deleted {
			continue
		}
		if item.generation != p.basis.Generation && item.send.State != rolelease.SendSettled && item.send.State != rolelease.SendEnded {
			continue
		}
		if item.send.Project != step.Project || item.send.State == rolelease.SendRefused {
			continue
		}
		if step.Lost != nil {
			if orig := item.send.OriginalCopy(); orig != nil && *orig != *step.Lost {
				continue
			}
		}
		got, err := rolelease.RecordDigest(item.send)
		if err != nil || got.String() != digest {
			continue
		}
		notice := &rolelease.PendingNotice{IDHash: item.idHash, Digest: digest}
		if item.send.Copy != nil {
			notice.Sequence = item.send.Copy.Sequence
		} else if item.send.Decision != nil {
			notice.Nonce = item.send.Decision.Nonce
		}
		start := rolelease.NoticeStartOf(in.Role, step.Project, rolelease.PendingSlot{Notice: notice}, item.send, nil)
		if !start.Read || start.Gone {
			return nil, fmt.Errorf("generation: %w: could not bind notice start for recovery marker", rolelease.ErrRecoveryRefused)
		}
		starts = append(starts, start)
	}
	if len(starts) == 0 {
		return nil, fmt.Errorf("generation: %w: no admission record matches recovery marker digest %s", rolelease.ErrRecoveryRefused, digest)
	}
	return starts, nil
}

func (p *recoveryPass) readSequence(ctx context.Context, sequence uint64) (rolelease.SequenceRead, error) {
	if err := p.driver.active(ctx, p.attempt); err != nil {
		return rolelease.SequenceRead{}, err
	}
	copy, err := p.driver.mailbox.Get(ctx, sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.SequenceRead{StreamID: p.basis.StreamID, Sequence: sequence, Empty: true}, nil
	}
	if err != nil {
		return rolelease.SequenceRead{}, err
	}
	if copy.StreamID != p.basis.StreamID || copy.Sequence != sequence {
		return rolelease.SequenceRead{}, fmt.Errorf("generation: %w: mailbox sequence read answered a different history or sequence", rolelease.ErrRecoveryRefused)
	}
	return rolelease.SequenceRead{StreamID: p.basis.StreamID, Sequence: sequence, Empty: false}, nil
}

func (p *recoveryPass) publishGap(ctx context.Context, template rolelease.Publish, starts []rolelease.NoticeStart) error {
	for {
		predecessor, existing, err := p.subjectPredecessor(ctx, template.Subject, template.MsgID)
		if err != nil {
			return err
		}
		publish, err := rolelease.BindRoleGapPredecessor(template, predecessor)
		if err != nil {
			return err
		}
		if existing != nil {
			ack := rolelease.Published{StreamID: existing.StreamID, Sequence: existing.Sequence, Duplicate: true}
			if !storedGap(publish, *existing, ack, starts) {
				return fmt.Errorf("generation: %w: the existing recovery marker differs from its publication", rolelease.ErrRecoveryRefused)
			}
			return p.verifyGapPredecessor(ctx, *existing)
		}
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return err
		}
		ack, err := p.driver.mailbox.Publish(ctx, publish)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		if err != nil {
			return err
		}
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return err
		}
		if ack.StreamID != p.basis.StreamID || ack.Sequence <= p.through || ack.Sequence > rolelease.MaxCounter {
			return fmt.Errorf("generation: %w: the recovery publication acknowledgement names a different history or invalid sequence", rolelease.ErrRecoveryRefused)
		}
		stored, err := p.driver.mailbox.Get(ctx, ack.Sequence)
		if err != nil {
			return err
		}
		if !storedGap(publish, stored, ack, starts) {
			return fmt.Errorf("generation: %w: the recovery publication acknowledgement does not name its stored marker", rolelease.ErrRecoveryRefused)
		}
		if err := p.verifyGapPredecessor(ctx, stored); err != nil {
			return err
		}
		info, err := p.driver.mailbox.Info(ctx)
		if err != nil {
			return err
		}
		if info.StreamID != p.basis.StreamID || info.LastSequence < max(p.through, ack.Sequence) {
			return fmt.Errorf("generation: %w: mailbox history changed while verifying the recovery marker", rolelease.ErrRecoveryRefused)
		}
		return p.driver.active(ctx, p.attempt)
	}
}

func (p *recoveryPass) verifyGapPredecessor(ctx context.Context, stored rolelease.MailboxCopy) error {
	var predecessor uint64
	for {
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return err
		}
		copies, err := p.driver.mailbox.Copies(ctx, stored.Subject, predecessor, 128)
		if err != nil {
			return err
		}
		if len(copies) == 0 || len(copies) > 128 {
			return fmt.Errorf("generation: %w: the stored recovery marker is absent from its subject history", rolelease.ErrRecoveryRefused)
		}
		for _, copy := range copies {
			if copy.StreamID != p.basis.StreamID || copy.Subject != stored.Subject || copy.Sequence <= predecessor || copy.Sequence > stored.Sequence {
				return fmt.Errorf("generation: %w: the stored recovery marker has inconsistent subject history", rolelease.ErrRecoveryRefused)
			}
			if copy.Sequence == stored.Sequence {
				claimed, valid := native.ParseSequence(gapHeader(stored, native.HeaderRolePredecessor))
				if !valid || claimed < predecessor || copy.MsgID != stored.MsgID || !bytes.Equal(copy.Body, stored.Body) {
					return fmt.Errorf("generation: %w: the stored recovery marker does not follow its subject predecessor", rolelease.ErrRecoveryRefused)
				}
				return p.driver.active(ctx, p.attempt)
			}
			predecessor = copy.Sequence
		}
	}
}

func (p *recoveryPass) subjectPredecessor(ctx context.Context, subject, msgID string) (uint64, *rolelease.MailboxCopy, error) {
	for {
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return 0, nil, err
		}
		before, err := p.driver.mailbox.Info(ctx)
		if err != nil {
			return 0, nil, err
		}
		if before.StreamID != p.basis.StreamID || before.LastSequence < p.through || before.LastSequence > rolelease.MaxCounter || before.FirstSequence == 0 && before.LastSequence != 0 || before.FirstSequence > before.LastSequence+1 {
			return 0, nil, fmt.Errorf("generation: %w: mailbox history changed before binding the recovery marker", rolelease.ErrRecoveryRefused)
		}
		var predecessor uint64
		var existing *rolelease.MailboxCopy
		for {
			if err := p.driver.active(ctx, p.attempt); err != nil {
				return 0, nil, err
			}
			const pageSize = 128
			copies, err := p.driver.mailbox.Copies(ctx, subject, predecessor, pageSize)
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
				// The decision read every marker through p.through and still asked for this one, so an
				// earlier marker under the id is of an earlier send, past the stream's duplicate window.
				if copy.MsgID == msgID && copy.Sequence > p.through {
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
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return 0, nil, err
		}
		after, err := p.driver.mailbox.Info(ctx)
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
		return predecessor, existing, p.driver.active(ctx, p.attempt)
	}
}

func storedGap(publish rolelease.Publish, stored rolelease.MailboxCopy, ack rolelease.Published, starts []rolelease.NoticeStart) bool {
	if stored.StreamID != ack.StreamID || stored.Sequence != ack.Sequence || len(starts) == 0 {
		return false
	}
	for _, start := range starts {
		if !rolelease.StoredAs(publish, stored, start) {
			return false
		}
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

func headerValue(headers native.Headers, name string) string {
	value := ""
	count := 0
	for _, field := range headers {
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

func gapHeader(copy rolelease.MailboxCopy, name string) string {
	return headerValue(copy.Headers, name)
}

func (p *recoveryPass) validateMarkers() error {
	for _, copy := range p.copies {
		if copy.Sequence <= p.checked {
			continue
		}
		if !strings.HasPrefix(copy.MsgID, "role-gap:") {
			continue
		}
		if gapHeader(copy, native.HeaderMailboxStreamID) != p.basis.StreamID {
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
		if copy.StreamID != p.basis.StreamID || gapHeader(copy, native.HeaderNatsMsgID) != copy.MsgID ||
			gapHeader(copy, native.HeaderMarker) != native.MarkerGap || !valid || sequence >= copy.Sequence {
			return refuse()
		}
		if condition := gapHeader(copy, native.HeaderNatsExpectedLastSubjectSequence); condition != "" && predecessor != condition {
			return refuse()
		}
		for _, prior := range p.copies {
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
				copy.MsgID != "role-gap:"+body.RangeID+":"+p.basis.StreamID {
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
	p.checked = p.through
	return nil
}

func (p *recoveryPass) scan(ctx context.Context) error {
	info, err := p.driver.mailbox.Info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID != p.basis.StreamID || info.LastSequence < max(p.through, p.basis.Tail) || info.LastSequence > rolelease.MaxCounter ||
		info.FirstSequence == 0 && info.LastSequence != 0 || info.FirstSequence > info.LastSequence+1 {
		return fmt.Errorf("generation: %w: mailbox history changed during recovery", rolelease.ErrRecoveryRefused)
	}
	first := max(info.FirstSequence, p.through+1)
	for sequence := first; sequence <= info.LastSequence; sequence++ {
		if err := p.driver.active(ctx, p.attempt); err != nil {
			return err
		}
		copy, err := p.driver.mailbox.Get(ctx, sequence)
		if errors.Is(err, rolelease.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if copy.StreamID != info.StreamID || copy.Sequence != sequence {
			return fmt.Errorf("generation: %w: mailbox scan answered a different history or sequence", rolelease.ErrRecoveryRefused)
		}
		if !strings.HasPrefix(copy.Subject, native.RoleMailboxPrefix) {
			continue
		}
		p.copies = append(p.copies, copy)
	}
	p.through = info.LastSequence
	return nil
}

// readEvidence reads the role dead letters and sender notices of role that the pass has not read yet.
// It reads subject by subject, since the notification stream holds every other message of the bus for
// days, and a read of it whole can outlast the attempt's deadline.
func (p *recoveryPass) readEvidence(ctx context.Context, role string) error {
	info, err := p.driver.notifications.Info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID == "" || info.LastSequence > rolelease.MaxCounter {
		return fmt.Errorf("generation: %w: notification history is invalid during recovery", rolelease.ErrRecoveryRefused)
	}
	const pageSize = 128
	for subject := range p.roles[role] {
		if _, read := p.evidence[subject]; read {
			continue
		}
		var found []rolelease.MailboxCopy
		var after uint64
		for {
			if err := p.driver.active(ctx, p.attempt); err != nil {
				return err
			}
			copies, err := p.driver.notifications.Copies(ctx, subject, after, pageSize)
			if err != nil {
				return err
			}
			if len(copies) > pageSize {
				return fmt.Errorf("generation: %w: notification subject read exceeded its page bound", rolelease.ErrRecoveryRefused)
			}
			if len(copies) == 0 {
				break
			}
			for _, copy := range copies {
				if copy.StreamID != info.StreamID || copy.Subject != subject || copy.Sequence <= after || copy.Sequence > rolelease.MaxCounter {
					return fmt.Errorf("generation: %w: notification history changed during recovery", rolelease.ErrRecoveryRefused)
				}
				after = copy.Sequence
			}
			found = append(found, copies...)
		}
		p.evidence[subject] = found
	}
	afterInfo, err := p.driver.notifications.Info(ctx)
	if err != nil {
		return err
	}
	if afterInfo.StreamID != info.StreamID || afterInfo.LastSequence < info.LastSequence {
		return fmt.Errorf("generation: %w: notification history changed during recovery", rolelease.ErrRecoveryRefused)
	}
	return nil
}

var noticeIDPrefix = strings.TrimSuffix(rolelease.NoticeMsgID("", ""), ":")

// SentNotice returns copy as a sender notice with the reason that its body states and any original
// copy coordinate that a session notice carries. It reports false for a message under another id,
// and for a notice whose body states no reason of a decision: its id alone proves neither a
// decision nor its nonce.
func SentNotice(copy rolelease.MailboxCopy) (rolelease.SentNotice, bool) {
	if !strings.HasPrefix(copy.MsgID, noticeIDPrefix) {
		return rolelease.SentNotice{}, false
	}
	var stated string
	var original *rolelease.StreamPosition
	var err error
	switch {
	case strings.HasPrefix(copy.Subject, bus.KeptSessionSubjectPrefix):
		var reason rolenotice.Reason
		reason, err = rolenotice.SenderNoticeReason(copy.Subject, copy.Body)
		if err == nil {
			var letter contracts.Envelope
			letter, err = rolenotice.DecodeSenderNotice(copy.Subject, copy.Body)
			if err == nil && letter.OriginalCopy != (contracts.EnvelopeOriginalCopy{}) {
				original = &rolelease.StreamPosition{
					StreamID: letter.OriginalCopy.StreamID,
					Sequence: uint64(letter.OriginalCopy.Sequence),
				}
			}
		}
		stated = string(reason)
	case strings.HasPrefix(copy.Subject, bus.KeptDaemonSubjectPrefix):
		var notice bus.KeptDaemonNotice
		err = json.Unmarshal(copy.Body, &notice)
		stated = notice.Reason
	case strings.HasPrefix(copy.Subject, bus.KeptExpiredSubjectPrefix):
		var notice bus.KeptCopyExpiry
		err = json.Unmarshal(copy.Body, &notice)
		stated = notice.FinalReason
	}
	if err != nil {
		return rolelease.SentNotice{}, false
	}
	switch reason := rolelease.NoticeReason(stated); reason {
	case rolelease.NoticeExpired, rolelease.NoticeLost, rolelease.NoticeRefused:
		return rolelease.SentNotice{MailboxCopy: copy, Reason: reason, Original: original}, true
	}
	return rolelease.SentNotice{}, false
}

func isMarker(copy rolelease.MailboxCopy) bool {
	return slices.ContainsFunc(copy.Headers, func(header native.HeaderField) bool { return header.Name == native.HeaderMarker })
}
