package rolelease

import (
	"context"
	"fmt"
	"time"
)

// SendBinding is what a bound record keeps of the import group that its keep-again send joined: the
// group's id; Owner, the id-hash of the admission key of the record that owns the group's copy,
// empty where the group held its final state at the join; Target, that copy's coordinate; and
// Deadline, its original deadline.
type SendBinding struct {
	GroupID  string
	Owner    string
	Target   StoredCopy
	Deadline time.Time
}

type bindingWire struct {
	GroupID  *string   `json:"group_id,omitzero"`
	Owner    *string   `json:"owner,omitzero"`
	Target   *copyWire `json:"target,omitzero"`
	Deadline *string   `json:"deadline,omitzero"`
}

func bindingToWire(b *SendBinding) *bindingWire {
	if b == nil {
		return nil
	}
	wire := &bindingWire{GroupID: new(b.GroupID), Target: copyToWire(&b.Target), Deadline: new(formatFixedTime(b.Deadline))}
	if b.Owner != "" {
		wire.Owner = new(b.Owner)
	}
	return wire
}

func bindingFromWire(c *recordCheck, w *bindingWire) *SendBinding {
	if w == nil {
		return nil
	}
	b := &SendBinding{GroupID: c.hex("binding.group_id", w.GroupID, 64), Deadline: c.time("binding.deadline", w.Deadline)}
	if w.Owner != nil {
		b.Owner = c.hex("binding.owner", w.Owner, 64)
	}
	if c.present("binding.target", w.Target != nil) {
		b.Target = *copyFromWire(c, "binding.target", *w.Target, keepAbsent)
	}
	return b
}

// OwnerRead is the one resolved source of a SEND record's answer: ReadOwner gives it for a record,
// and JoinKeepAgain for a bound join. Send is the record whose state answers, read at Key as Read.
// Group is set instead where that record is gone and the group holds its final state, which answers.
// With neither, the evidence is missing and the send answers unavailable. Notice is the caller's to
// fill in: the stored notice of the loss that OwedLoss names, nil where it found none.
type OwnerRead struct {
	Key    string
	Read   Entry
	Send   *SendRecord
	Group  *ImportGroup
	Notice *SentNotice
}

// OwedLoss returns the record whose lost answer waits for its stored notice, or nil where no answer
// waits for one. The caller looks for that notice as for every loss of this record, by its
// publication id, its decision's nonce and its own sender's destination.
func (o OwnerRead) OwedLoss() *SendRecord {
	if o.Send == nil || !o.Send.owesLoss() {
		return nil
	}
	return o.Send
}

func (r SendRecord) owesLoss() bool {
	return r.State == SendEnded && r.Decision.Origin == LossRecovery && r.Decision.Owed && !r.Unaddressed()
}

func (o OwnerRead) situation(lease RoleRecord) (SendSituation, *StoredCopy) {
	switch {
	case lease.Lease.Undecided != nil:
	case o.Send != nil && ImportRecordEffective(lease, *o.Send):
		return o.Send.situation(o.Notice)
	case o.Group != nil && o.Group.Outcome.Final == ImportLost:
		return refusedSituation(o.Group.Outcome.Answer), nil
	case o.Group != nil && o.Group.Outcome.Final != "":
		return positiveSituation(&o.Group.Outcome.Answer), &o.Group.Target
	}
	return SendSituation{Condition: ConditionPending}, nil
}

func (r SendRecord) situation(notice *SentNotice) (SendSituation, *StoredCopy) {
	switch {
	case r.State == SendStored || r.State == SendSettled:
		copy := r.OriginalCopy()
		if copy == nil {
			copy = r.Copy
		}
		return positiveSituation(r.Answer), copy
	case r.State == SendRefused, r.State == SendEnded && (!r.owesLoss() || lossTold(r, notice)):
		return refusedSituation(*r.Answer), nil
	}
	return SendSituation{Condition: ConditionPending}, nil
}

func positiveSituation(answer *SelectedAnswer) SendSituation {
	if answer == nil {
		return SendSituation{Condition: ConditionStored}
	}
	return SendSituation{Condition: SendCondition(answer.Outcome), Holder: answer.Holder}
}

func refusedSituation(answer SelectedAnswer) SendSituation {
	return SendSituation{Condition: ConditionRefused, Reason: answer.Reason, Holder: answer.Holder}
}

// ReadOwner resolves the source of the answer of the SEND record at key, read at read, after lease,
// the lease of its role. An ordinary record is its own. A bound record's is the record that owns its
// group's copy, or the group itself once that record is gone and the group holds its final state.
//
// Both are read in the generation of lease alone. The join and every move put them there, and an
// earlier generation can hold a version from before a loss or a purge. An answer that does not
// reflect both the bound record and the lease is ErrReadBehind. An undecided mark refuses the read with
// ErrUndecided, and the send is answered unavailable.
func ReadOwner(ctx context.Context, bucket Bucket, lease RoleRecord, key string, read Entry) (OwnerRead, error) {
	if lease.Lease.Undecided != nil {
		return OwnerRead{}, fmt.Errorf("%w: %s", ErrUndecided, lease.Key)
	}
	send, err := readSend(key, read)
	if err != nil {
		return OwnerRead{}, err
	}
	if send.Binding == nil {
		return OwnerRead{Key: key, Read: read, Send: &send}, nil
	}
	role, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return OwnerRead{}, err
	}
	if role.Role != send.Role {
		return OwnerRead{}, fmt.Errorf("%w: %s is not the lease of role %s", ErrInvalidRequest, lease.Key, send.Role)
	}
	since := max(read.Revision, lease.Revision)
	owner := OwnerRead{}
	if send.Binding.Owner != "" {
		if owner.Key, err = FormatKey(KeyInfo{Kind: KindAdmission, Generation: role.Generation, IDHash: send.Binding.Owner}); err != nil {
			return OwnerRead{}, err
		}
		entry, held, err := readSince(ctx, bucket, owner.Key, since)
		if err != nil {
			return OwnerRead{}, err
		}
		if held {
			record, err := readSend(owner.Key, entry)
			return OwnerRead{Key: owner.Key, Read: entry, Send: &record}, err
		}
	}
	groupKey, err := FormatKey(KeyInfo{Kind: KindImportGroup, Generation: role.Generation, Role: send.Role, GroupID: send.Binding.GroupID})
	if err != nil {
		return OwnerRead{}, err
	}
	entry, held, err := readSince(ctx, bucket, groupKey, since)
	if err != nil || !held {
		return owner, err
	}
	group, err := DecodeImportGroup(groupKey, entry.Value)
	if err != nil {
		return OwnerRead{}, err
	}
	if group.Outcome.Final != "" && group.Target.same(send.Binding.Target) {
		owner.Group = &group
	}
	return owner, nil
}

// ReadGroupOwner resolves the source of the answer of group, which lease commits: the group itself
// once it holds its final state, and otherwise the SEND record that owns its copy, in the generation
// of lease. A move or an import that leaves the owner in an earlier generation writes the final state
// into the group, so no owner is looked for there.
//
// An index key of the copy names the owner. It is looked for in every generation, because a finished
// owner is carried without one, and a record's id-hash is the same in each. The owner counts only
// where its own copy is the group's target. An undecided mark refuses the read as it refuses ReadOwner.
func ReadGroupOwner(ctx context.Context, bucket Bucket, lease RoleRecord, group ImportGroup) (OwnerRead, error) {
	if lease.Lease.Undecided != nil {
		return OwnerRead{}, fmt.Errorf("%w: %s", ErrUndecided, lease.Key)
	}
	if group.Outcome.Final != "" {
		return OwnerRead{Group: &group}, nil
	}
	role, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return OwnerRead{}, err
	}
	filter := fmt.Sprintf("seq.*.%s.*.%d", role.Role, group.Target.Sequence)
	listing, err := bucket.List(ctx, filter)
	if err != nil {
		return OwnerRead{}, err
	}
	if err := listing.whole(filter); err != nil {
		return OwnerRead{}, err
	}
	tried := map[string]bool{}
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		index, err := DecodeIndexEntry(e.Key, e.Value)
		if err != nil {
			return OwnerRead{}, err
		}
		owner, err := keyOf(KindAdmission, index.Admission)
		if err != nil {
			return OwnerRead{}, err
		}
		owner.Generation = role.Generation
		key, err := FormatKey(owner)
		if err != nil {
			return OwnerRead{}, err
		}
		if tried[key] {
			continue
		}
		tried[key] = true
		read, held, err := readSince(ctx, bucket, key, lease.Revision)
		if err != nil {
			return OwnerRead{}, err
		}
		if !held {
			continue
		}
		send, err := readSend(key, read)
		if err != nil {
			return OwnerRead{}, err
		}
		if send.Role == role.Role && send.ownsTarget(group.Target) {
			return OwnerRead{Key: key, Read: read, Send: &send}, nil
		}
	}
	return OwnerRead{}, nil
}

func (r SendRecord) ownsTarget(target StoredCopy) bool {
	original := r.OriginalCopy()
	return (r.Path == PathCanonical || r.Converted) && (original != nil && original.same(target) || r.Copy != nil && r.Copy.same(target))
}

func readSince(ctx context.Context, bucket Bucket, key string, revision uint64) (Entry, bool, error) {
	entry, held, err := leaderRead(ctx, bucket, key)
	if err != nil {
		return Entry{}, false, err
	}
	return entry, held, reflects(entry, revision)
}

func (b SendBinding) owns(key string) bool {
	info, err := keyOf(KindAdmission, key)
	return err == nil && info.IDHash == b.Owner
}

// AdmitJoined is the first step of a keep-again send that JoinKeepAgain bound to an import group, on
// lookup as the join returned it, with the loss notice that its Owner asks for filled in. While the
// owner of the group's copy gives no answer, or an undecided mark closes the role, the send answers
// unavailable and nothing is written. Otherwise the one batch of RetryPersistAnswer creates the send's
// bound record with its first-answer time, and writes the lease, the group and the owner again at the
// revisions read.
//
// Nothing has to hold the owner for the bound record. Whatever ends the owner in the serving
// generation, its purge, a move or an import, writes its outcome into the group as the final state,
// which answers from then on, and the group is never deleted. The send stores no copy, and neither its
// record nor its answer changes the message's deadline or retention.
func AdmitJoined(send CanonicalSend, lookup SendLookup, now time.Time) (RetryDecision, error) {
	unavailable := func() (RetryDecision, error) {
		a, err := DecideRoleSendAnswer(SendSituation{Condition: ConditionPending})
		return RetryDecision{Step: RetryAnswer, Answer: a}, err
	}
	if lookup.open() != nil {
		return unavailable()
	}
	lease, group, err := lookup.follows(send)
	if err != nil {
		return RetryDecision{}, err
	}
	join := lookup.Join
	if group == "" || join == nil || join.Group != group || join.Case != JoinBound {
		return RetryDecision{}, fmt.Errorf("%w: the send of %s is bound to no import group", ErrLookupUnbound, lookup.Key)
	}
	if now.IsZero() {
		return RetryDecision{}, fmt.Errorf("%w: the first answer has no time", ErrInvalidRequest)
	}
	owner := lookup.Owner
	s, _ := owner.situation(lookup.Lease)
	if s.Condition == ConditionPending || owner.Send != nil && (owner.Send.Role != send.Role || owner.Send.Project != send.Project) {
		return unavailable()
	}
	target, err := keyOf(KindImportGroup, group)
	if err != nil {
		return RetryDecision{}, err
	}
	record := send.newRecord(SendBound)
	record.AnsweredAt = now
	record.Binding = &SendBinding{GroupID: target.GroupID, Target: join.Copy, Deadline: join.Deadline}
	ops := []KeyOp{lease, UpdateOp(group, join.Read.Value, join.Read.Revision)}
	if owner.Send != nil {
		own, err := keyOf(KindAdmission, owner.Key)
		if err != nil {
			return RetryDecision{}, err
		}
		record.Binding.Owner = own.IDHash
		ops = append(ops, UpdateOp(owner.Key, owner.Read.Value, owner.Read.Revision))
	}
	value, err := EncodeAdmissionRecord(lookup.Key, AdmissionRecord{Send: &record})
	if err != nil {
		return RetryDecision{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteNewAdmission}, append([]KeyOp{CreateOp(lookup.Key, value)}, ops...)...)
	return RetryDecision{Step: RetryPersistAnswer, Write: &batch}, nil
}

// finished reports whether the send is over and its record owes no write.
func (r SendRecord) finished() bool {
	return (r.State == SendSettled || r.State == SendRefused || r.State == SendEnded) && !r.WakePending && (r.Decision == nil || !r.Decision.Owed)
}

// carried reports whether every move takes the record along, whatever names it: one that is not
// finished, that owes the report of its stage, or that had no first answer yet. A move leaves only a
// finished and answered record behind.
func (r SendRecord) carried() bool {
	return !r.finished() || r.StageDebt || r.AnsweredAt.IsZero()
}

// answersAt reports whether the record had its first answer and keeps it at now.
func (r SendRecord) answersAt(now time.Time) bool {
	return !r.AnsweredAt.IsZero() && now.Before(r.AnsweredAt.Add(AnswerWindow))
}

// PurgeBoundRecord is the purge of the bound record at key, read at read, at or past AnswerWindow of
// its first answer: the delete of that one key at its revision. It needs owner as ReadOwner gave it,
// the owner finished with every write that it owed, or the group with its final state. Neither can
// change back, so the batch has no condition on them, and the owner and its index key stay as they
// are. An owner that is gone while the group holds no final state is lost evidence: the record stays,
// and answers unavailable.
func PurgeBoundRecord(key string, read Entry, owner OwnerRead, now time.Time) (Batch, error) {
	record, err := readSend(key, read)
	if err != nil {
		return Batch{}, err
	}
	if record.Binding == nil {
		return Batch{}, fmt.Errorf("%w: the record is %s, not bound", ErrRecordState, record.State)
	}
	if record.answersAt(now) {
		return Batch{}, fmt.Errorf("%w: the record keeps its first answer until %s", ErrRecordState, record.AnsweredAt.Add(AnswerWindow))
	}
	switch {
	case owner.Send != nil && !record.Binding.owns(owner.Key):
		return Batch{}, fmt.Errorf("%w: %q is not the key of the owner that %s names", ErrInvalidRequest, owner.Key, key)
	case owner.Send != nil && !owner.Send.finished():
		return Batch{}, fmt.Errorf("%w: the owner %s is %s and not finished", ErrRecordState, owner.Key, owner.Send.State)
	case owner.Send == nil && (owner.Group == nil || owner.Group.Outcome.Final == ""):
		return Batch{}, fmt.Errorf("%w: neither an owner nor a final state of its group answers for %s", ErrRecordState, key)
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteAdmissionPurge}, DeleteOp(key, read.Revision)), nil
}

// ReadTargetGroup reads the import group that can name the SEND record at key as the owner of its
// copy, for the purge of that record: the group of its message's keep-again pair, read after lease.
// It is nil for a record that no keep-again send can join.
func ReadTargetGroup(ctx context.Context, bucket Bucket, lease LeaseRead, key string, read Entry) (*KeyRead, error) {
	send, err := readSend(key, read)
	if err != nil {
		return nil, err
	}
	groupKey, err := send.targetGroup(key)
	if err != nil || groupKey == "" {
		return nil, err
	}
	entry, held, err := readSince(ctx, bucket, groupKey, lease.Entry.Revision)
	if err != nil {
		return nil, err
	}
	if !held {
		entry = Entry{Key: groupKey}
	}
	return &KeyRead{Entry: entry, Found: held}, nil
}

func (r SendRecord) targetGroup(key string) (string, error) {
	source, err := r.NoticeInputs()
	if err != nil || r.Path != PathCanonical && !r.Converted {
		return "", nil
	}
	if !isKeepAgainPair(source.Source, source.EventID, source.SourceEventID) {
		return "", nil
	}
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return "", err
	}
	return keepAgainGroupKey(info.Generation, r.Role, source.EventID, source.SourceEventID)
}

// finalWrites are the operations that the purge of the record at key adds for its import group: the
// group with the record's outcome as its final state where it targets the record, or as read where it
// does not. Without a group the lease is written again instead, because every import writes it too, so
// none can bind the record that the purge takes.
func (r SendRecord) finalWrites(key string, group *KeyRead, lease RoleRecord) ([]KeyOp, error) {
	groupKey, err := r.targetGroup(key)
	if err != nil || groupKey == "" || lease.State == RecordAbsent {
		return nil, err
	}
	if group == nil || group.Entry.Key != groupKey {
		return nil, fmt.Errorf("%w: the purge of %s needs the read of %s", ErrIncompleteEvidence, key, groupKey)
	}
	if !group.Found {
		value, err := EncodeLease(lease.Lease)
		return []KeyOp{UpdateOp(lease.Key, value, lease.Revision)}, err
	}
	held, err := DecodeImportGroup(groupKey, group.Entry.Value)
	if err != nil {
		return nil, err
	}
	if !r.ownsTarget(held.Target) {
		return []KeyOp{UpdateOp(groupKey, group.Entry.Value, group.Entry.Revision)}, nil
	}
	held.Outcome = r.finalOutcome()
	value, err := EncodeImportGroup(groupKey, held)
	return []KeyOp{UpdateOp(groupKey, value, group.Entry.Revision)}, err
}

func (r SendRecord) finalOutcome() ImportOutcome {
	outcome := ImportOutcome{Answer: SelectedAnswer{Outcome: OutcomeStored}, Final: ImportSettled}
	if r.Answer != nil {
		outcome.Answer = *r.Answer
	}
	switch {
	case r.State == SendEnded:
		outcome.Final = ImportLost
	case r.Decision != nil && r.Decision.Reason == NoticeExpired:
		outcome.Final = ImportExpired
	}
	return outcome
}
