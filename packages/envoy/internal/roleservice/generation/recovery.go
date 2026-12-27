package generation

import (
	"bytes"
	"context"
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
)

type moveRecovery struct {
	driver       *Driver
	attempt      uint64
	basis        rolelease.RecoveryBasis
	keys         rolelease.Listing
	keysRead     bool
	copies       []rolelease.MailboxCopy
	copiesRead   bool
	deadLetters  []rolelease.MailboxCopy
	notices      []rolelease.SentNotice
	evidenceRead bool
	roleSubjects map[string][]string
	subjectRead  map[string]bool
	sequences    []rolelease.SequenceRead
	roles        []string
	through      uint64
	bound        uint64
	checked      int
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
	if err := r.listKeys(ctx); err != nil {
		return nil, err
	}
	plan, err := rolelease.MoveCopy(copy, movingAck, r.keys, basis)
	if err != nil {
		return nil, err
	}
	plan, err = rolelease.ReconcileCopy(plan, basis, r.copies)
	if err != nil {
		return nil, err
	}
	if len(plan.Batches) != 0 {
		r.keysRead = false
		for _, batch := range plan.Batches {
			ack, err := d.apply(ctx, attempt, batch)
			if err != nil {
				return nil, err
			}
			r.bound = max(r.bound, ack)
		}
		if err := r.listKeys(ctx); err != nil {
			return nil, err
		}
	}
	subjects, err := r.findRoles()
	if err != nil {
		return nil, err
	}
	if err := r.readEvidence(ctx, subjects); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *moveRecovery) listKeys(ctx context.Context) error {
	r.keysRead = false
	listing, err := r.driver.list(ctx, r.bound)
	if err != nil {
		return err
	}
	r.keys, r.keysRead = listing, true
	return nil
}

// findRoles sets the roles to recover and returns the notification subjects that can hold evidence
// of a decision of one of their sends.
func (r *moveRecovery) findRoles() ([]string, error) {
	byRole, allSubjects := make(map[string]map[string]bool), make(map[string]bool)
	ensureRole := func(role string) map[string]bool {
		if byRole[role] == nil {
			byRole[role] = make(map[string]bool)
		}
		return byRole[role]
	}
	addSubject := func(role, subject string) {
		ensureRole(role)[subject] = true
		allSubjects[subject] = true
	}
	found := func(send rolelease.SendRecord) {
		ensureRole(send.Role)
		for _, subject := range evidenceSubjects(send) {
			addSubject(send.Role, subject)
		}
	}
	for _, entry := range r.keys.Entries {
		if entry.Deleted {
			continue
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return nil, err
		}
		switch info.Kind {
		case rolelease.KindLease:
			if info.Generation == r.basis.Generation {
				ensureRole(info.Role)
				lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
				if err != nil {
					return nil, err
				}
				if lease.Active != nil {
					if claim, err := contracts.RoleClaimOf(info.Role); err == nil {
						for project := range lease.Active.Projects {
							if subject, err := native.RoleDeadLetterSubject(project, claim.Role); err == nil {
								addSubject(info.Role, subject)
							}
						}
					}
				}
			}
		case rolelease.KindAdmission:
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return nil, err
			}
			if record.Send != nil {
				found(*record.Send)
			}
		}
	}
	for _, copy := range r.copies {
		if copy.Sequence > r.basis.Tail || !strings.HasPrefix(copy.Subject, native.RoleMailboxPrefix) || isMarker(copy) {
			continue
		}
		envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return nil, &rolelease.RecoveryRefusal{Sequence: copy.Sequence, Err: err}
		}
		found(rolelease.SendRecord{
			Role: wrapper.Role, Project: wrapper.Project, SenderKind: wrapper.SenderKind, Caller: wrapper.Caller,
			Anchor: wrapper.Anchor, StatedSender: native.StatedSender(envelope), Message: string(envelope),
		})
	}
	r.roles = slices.Sorted(maps.Keys(byRole))
	r.roleSubjects = make(map[string][]string, len(byRole))
	for _, role := range r.roles {
		r.roleSubjects[role] = slices.Sorted(maps.Keys(byRole[role]))
	}
	return slices.Sorted(maps.Keys(allSubjects)), nil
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
			case step.Action == rolelease.RecoverSequence:
				seqRead, err := r.readSequence(ctx, step.Sequence)
				if err != nil {
					return err
				}
				r.sequences = append(r.sequences, seqRead)
			case step.Write != nil:
				r.keysRead = false
				ack, err := r.driver.apply(ctx, r.attempt, *step.Write)
				if err != nil {
					return err
				}
				r.bound = max(r.bound, ack)
				if err := r.listKeys(ctx); err != nil {
					return err
				}
			case step.Publish != nil && isGapMarkerStep(step.Action):
				starts, err := r.noticeStarts(ctx, in, step)
				if err != nil {
					return err
				}
				if err := r.publishGap(ctx, *step.Publish, starts); err != nil {
					return err
				}
			default:
				return fmt.Errorf("generation: recovery step %q has no pre-complete operation", step.Action)
			}
		}
	}
	return r.driver.active(ctx, r.attempt)
}

func isGapMarkerStep(action rolelease.RecoveryAction) bool {
	switch action {
	case rolelease.RecoverRange, rolelease.RecoverEvidence, rolelease.RecoverRepairMarker, rolelease.RecoverLossMarker:
		return true
	default:
		return false
	}
}

func (r *moveRecovery) noticeStarts(ctx context.Context, in rolelease.RecoveryInput, step rolelease.RecoveryStep) ([]rolelease.NoticeStart, error) {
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
		key, err := slot.AdmissionKey(r.basis.Generation)
		if err != nil {
			return nil, err
		}
		for _, entry := range r.keys.Entries {
			if entry.Key != key {
				continue
			}
			if entry.Deleted {
				return []rolelease.NoticeStart{rolelease.NoticeStartOf(*slot, rolelease.SendRecord{}, rolelease.ErrNotFound)}, nil
			}
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return nil, err
			}
			if record.Send == nil {
				return []rolelease.NoticeStart{rolelease.NoticeStartOf(*slot, rolelease.SendRecord{}, rolelease.ErrNotFound)}, nil
			}
			return []rolelease.NoticeStart{rolelease.NoticeStartOf(*slot, *record.Send, nil)}, nil
		}
		absent, err := r.driver.store.Absent(ctx, key)
		if err != nil {
			return nil, err
		}
		if !absent {
			return nil, rolelease.ErrAbsenceUnconfirmed
		}
		return []rolelease.NoticeStart{rolelease.NoticeStartOf(*slot, rolelease.SendRecord{}, rolelease.ErrNotFound)}, nil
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
	for _, entry := range r.keys.Entries {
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
		if item.generation != r.basis.Generation && item.send.State != rolelease.SendSettled && item.send.State != rolelease.SendEnded {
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
		notice := &rolelease.PendingNotice{IDHash: item.idHash}
		if item.send.Copy != nil {
			notice.Sequence = item.send.Copy.Sequence
		} else if item.send.Decision != nil {
			notice.Nonce = item.send.Decision.Nonce
		}
		start := rolelease.NoticeStartOf(rolelease.PendingSlot{Notice: notice}, item.send, nil)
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

func (r *moveRecovery) readSequence(ctx context.Context, sequence uint64) (rolelease.SequenceRead, error) {
	if err := r.driver.active(ctx, r.attempt); err != nil {
		return rolelease.SequenceRead{}, err
	}
	copy, err := r.driver.mailbox.Get(ctx, sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.SequenceRead{StreamID: r.basis.StreamID, Sequence: sequence, Empty: true}, nil
	}
	if err != nil {
		return rolelease.SequenceRead{}, err
	}
	if copy.StreamID != r.basis.StreamID || copy.Sequence != sequence {
		return rolelease.SequenceRead{}, fmt.Errorf("generation: %w: mailbox sequence read answered a different history or sequence", rolelease.ErrRecoveryRefused)
	}
	return rolelease.SequenceRead{StreamID: r.basis.StreamID, Sequence: sequence, Empty: false}, nil
}

func (r *moveRecovery) publishGap(ctx context.Context, template rolelease.Publish, starts []rolelease.NoticeStart) error {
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
			if !storedGap(publish, *existing, ack, starts) {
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
		if ack.StreamID != r.basis.StreamID || ack.Sequence <= r.through || ack.Sequence > rolelease.MaxCounter {
			return fmt.Errorf("generation: %w: the recovery publication acknowledgement names a different history or invalid sequence", rolelease.ErrRecoveryRefused)
		}
		stored, err := r.driver.mailbox.Get(ctx, ack.Sequence)
		if err != nil {
			return err
		}
		if !storedGap(publish, stored, ack, starts) {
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
				// The decision read every marker through r.through and still asked for this one, so an
				// earlier marker under the id is of an earlier send, past the stream's duplicate window.
				if copy.MsgID == msgID && copy.Sequence > r.through {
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

func (r *moveRecovery) listsComplete(role string) bool {
	if !r.keysRead || r.keys.LastSequence < r.bound || !r.copiesRead || r.through < r.basis.Tail || !r.evidenceRead {
		return false
	}
	subjects, ok := r.roleSubjects[role]
	if !ok {
		return false
	}
	for _, subject := range subjects {
		if !r.subjectRead[subject] {
			return false
		}
	}
	return true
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
	return rolelease.RecoveryInput{
		Basis: r.basis, Role: role, Lease: read, Keys: r.keys, Copies: r.copies,
		DeadLetters: r.deadLetters, Notices: r.notices, Sequences: r.sequences,
		Read: r.listsComplete(role), Now: r.driver.clock.Now(),
	}, nil
}

func (r *moveRecovery) scan(ctx context.Context) error {
	r.copiesRead = false
	info, err := r.driver.mailbox.Info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID != r.basis.StreamID || info.LastSequence < max(r.through, r.basis.Tail) || info.LastSequence > rolelease.MaxCounter ||
		info.FirstSequence == 0 && info.LastSequence != 0 || info.FirstSequence > info.LastSequence+1 {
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
		if !strings.HasPrefix(copy.Subject, native.RoleMailboxPrefix) {
			// A vanished role copy counts as received only while no message of any subject stands at its
			// sequence, so the decision needs this one's position and none of its body.
			copy = rolelease.MailboxCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, Subject: copy.Subject}
		}
		r.copies = append(r.copies, copy)
	}
	r.through = info.LastSequence
	r.copiesRead = true
	return nil
}

// readEvidence reads the role dead letters and sender notices on subjects. It reads subject by
// subject, since the notification stream holds every other message of the bus for days, and a read
// of it whole can outlast the attempt's deadline.
func (r *moveRecovery) readEvidence(ctx context.Context, subjects []string) error {
	r.evidenceRead = false
	r.subjectRead = make(map[string]bool, len(subjects))
	r.deadLetters, r.notices = nil, nil
	info, err := r.driver.notifications.Info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID == "" || info.LastSequence > rolelease.MaxCounter {
		return fmt.Errorf("generation: %w: notification history is invalid during recovery", rolelease.ErrRecoveryRefused)
	}
	const pageSize = 128
	for _, subject := range subjects {
		var after uint64
		for {
			if err := r.driver.active(ctx, r.attempt); err != nil {
				return err
			}
			copies, err := r.driver.notifications.Copies(ctx, subject, after, pageSize)
			if err != nil {
				return err
			}
			if len(copies) > pageSize {
				return fmt.Errorf("generation: %w: notification subject read exceeded its page bound", rolelease.ErrRecoveryRefused)
			}
			if len(copies) == 0 {
				r.subjectRead[subject] = true
				break
			}
			for _, copy := range copies {
				if copy.StreamID != info.StreamID || copy.Subject != subject || copy.Sequence <= after || copy.Sequence > rolelease.MaxCounter {
					return fmt.Errorf("generation: %w: notification history changed during recovery", rolelease.ErrRecoveryRefused)
				}
				after = copy.Sequence
				if strings.HasPrefix(subject, native.RoleDeadLetterPrefix) {
					r.deadLetters = append(r.deadLetters, copy)
				} else if notice, ok := SentNotice(copy); ok {
					r.notices = append(r.notices, notice)
				}
			}
		}
	}
	afterInfo, err := r.driver.notifications.Info(ctx)
	if err != nil {
		return err
	}
	if afterInfo.StreamID != info.StreamID || afterInfo.LastSequence < info.LastSequence {
		return fmt.Errorf("generation: %w: notification history changed during recovery", rolelease.ErrRecoveryRefused)
	}
	r.evidenceRead = true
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
