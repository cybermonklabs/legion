package rolelease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SendRetry is a same-id SEND retry as the answer-from-record decision takes it: the retry's
// current projects, the condition that completing an accepting record reached ("" before the
// completion runs), and the settings and role state that decide a move's start. The record it
// answers from is the one that LookUpSend found for the retry's caller, so the decision compares no
// caller. Lease is the role's lease as that lookup followed it. Owner is what ReadOwner gave for the
// record, with the notice of the loss that it owes; an ordinary record needs only that notice of it.
type SendRetry struct {
	Projects        []string
	Waiting         SendCondition
	LegacyRoleRoute bool
	FirstUseMoves   bool
	NoLease         bool
	Lease           RoleRecord
	Owner           OwnerRead
}

// RetryStep is what a same-id SEND retry does.
type RetryStep string

// RetryAnswer exposes an answer. RetryComplete completes an accepting record first.
// RetryPersistAnswer applies Write and decides again from storage, exposing no outcome before
// the first reply's retention anchor is durable.
const (
	RetryAnswer        RetryStep = "answer"
	RetryComplete      RetryStep = "complete"
	RetryPersistAnswer RetryStep = "persist_answer"
)

// RetryDecision is a same-id SEND retry's next step. Answer is set only for RetryAnswer, and Write
// only for RetryPersistAnswer. Copy is the coordinate of a stored or delivered answer, and the only
// one that such an answer may name: the send's copy, or for a bound record the copy that it joined.
// StartMove requests the role's first-use move.
type RetryDecision struct {
	Step      RetryStep
	Answer    RoleSendAnswer
	Copy      *StoredCopy
	StartMove bool
	Write     *Batch
}

// AnswerSendRetry decides a same-id SEND retry over record, keeping the record's persistence state
// apart from its wire answer. A retry whose current projects lack the record's project is refused
// forbidden_caller, which names none of the record's outcome, holder or sequence and writes nothing,
// unless that refusal is itself the record's outcome, which is anchored as any other. An open legacy
// action or an uncertain record answers unavailable with PendingRetryAfterMS, executes nothing, and
// starts the role's move while firstUseMoves is true and the role has no lease. An accepting record
// is completed from its copy first, and answers unavailable only while that completion waits. A
// stored or settled record answers its selected answer and holder when it holds one, and stored
// otherwise; a refused or ended record answers its refusal, apart from a record that a recovery
// ended, which answers unavailable with PendingRetryAfterMS and anchors nothing while the loss is
// owed and retry holds no stored notice of it. That notice is this loss's by its reason and
// publication digest, and by its id under the decision's nonce or the send's own copy that it states;
// where no record names that copy, by the nonce alone. With it the retry answers at once, and the
// slot and the debt stay for their clear. A bound record answers by the same rules from retry.Owner,
// and unavailable where that holds no evidence. The first authorized outcome decision returns
// RetryPersistAnswer with no outcome; its conditional write must commit before the caller reads and
// decides again. That commit issues the logical answer even if the physical reply waits or is lost.
// Later attempts reuse the winning anchor. While an undecided mark closes the role every retry answers
// unavailable and writes nothing, also one of a send that had its answer. A CONTROL record refuses the SEND.
func AnswerSendRetry(key string, read Entry, retry SendRetry, now time.Time) (RetryDecision, error) {
	record, err := readAdmission(key, read)
	if err != nil {
		return RetryDecision{}, err
	}
	if record.Send == nil {
		return RetryDecision{}, fmt.Errorf("%w: a SEND reuses the id of a CONTROL", ErrAdmissionReuse)
	}
	send := *record.Send
	answer := func(s SendSituation) (RetryDecision, error) {
		a, err := DecideRoleSendAnswer(s)
		return RetryDecision{Step: RetryAnswer, Answer: a}, err
	}
	if retry.Lease.Lease.Undecided != nil || !ImportRecordEffective(retry.Lease, send) {
		return answer(SendSituation{Condition: ConditionPending})
	}
	forbidden := send.State == SendRefused && send.Answer.Reason == ReasonForbiddenCaller
	switch {
	case !forbidden && !visible(send.Project, retry.Projects):
		return answer(SendSituation{Condition: ConditionRefused, Reason: ReasonForbiddenCaller})
	case openAction(send):
		d, err := answer(SendSituation{Condition: ConditionPending})
		d.StartMove = retry.FirstUseMoves && retry.NoLease
		return d, err
	case send.State == SendAccepting:
		switch retry.Waiting {
		case "":
			return RetryDecision{Step: RetryComplete}, nil
		case ConditionPending, ConditionMailboxFull, ConditionLeaseStoreFull:
			return answer(SendSituation{Condition: retry.Waiting, LegacyRoleRoute: retry.LegacyRoleRoute})
		}
		return RetryDecision{}, fmt.Errorf("rolelease: %q is no condition that a completion waits at", retry.Waiting)
	}
	s, copy := send.situation(retry.Owner.Notice)
	if send.Binding != nil {
		if o := retry.Owner; o.Send != nil && !send.Binding.owns(o.Key) {
			return RetryDecision{}, fmt.Errorf("%w: %q is not the key of the owner that %s names", ErrInvalidRequest, o.Key, key)
		}
		s, copy = retry.Owner.situation(retry.Lease)
	}
	if s.Condition == ConditionPending || !send.AnsweredAt.IsZero() {
		d, err := answer(s)
		d.Copy = copy
		return d, err
	}
	if now.IsZero() {
		return RetryDecision{}, fmt.Errorf("%w: the first answer has no time", ErrInvalidRequest)
	}
	send.AnsweredAt = now
	batch, err := sendUpdate(key, read.Revision, send, WriteAdmissionTransition)
	if err != nil {
		return RetryDecision{}, err
	}
	return RetryDecision{Step: RetryPersistAnswer, Write: &batch}, nil
}

func lossTold(send SendRecord, notice *SentNotice) bool {
	if notice == nil {
		return false
	}
	digest, err := RecordDigest(send)
	if err != nil {
		return false
	}
	n := PendingNotice{PublicationID: send.PublicationID, Digest: digest.String(), Reason: NoticeLost}
	return n.toldBy(*notice, send.OriginalCopy(), send.Decision.Nonce)
}

// SendIdentity is a send as its lookup takes it: its verified sender, its publication id, the stated
// sender that the shared stated-sender reader gives, and the time of the send, which decides whether
// an answer of an earlier generation still counts.
type SendIdentity struct {
	Sender        VerifiedSender
	PublicationID string
	StatedSender  string
	At            time.Time
}

// LookupStep is what the lookup of a send found.
type LookupStep string

// LookupOwn answers from the record under the send's own key. LookupImported answers from the
// imported record of its publication id. LookupRefused answers forbidden_caller, writes nothing and
// names none of the imported record's outcome, holder or sequence. LookupNew decides the send as a
// send of its own under its own key.
const (
	LookupOwn      LookupStep = "own"
	LookupImported LookupStep = "imported"
	LookupRefused  LookupStep = "refused"
	LookupNew      LookupStep = "new"
)

// SendLookup is what LookUpSend found: its step, the key that it read and the leader read and
// record there, or for LookupNew the send's own key in the serving generation and no record. Lease
// is the role's lease that the lookup followed, and Join the decision of JoinKeepAgain, nil until
// it ran. Owner is what a bound join answers from, which AdmitJoined takes with its notice.
type SendLookup struct {
	Step   LookupStep
	Key    string
	Read   Entry
	Record AdmissionRecord
	Lease  RoleRecord
	Join   *KeepAgainJoin
	Owner  OwnerRead
}

// LookUpSend looks a send up in the generation of lease, the lease of the send's role as its caller
// read it before the lookup. It reads the key of the send's own verified sending caller and
// publication id, in that generation and then in each earlier one that the complete keys' from links
// name. Only where no generation holds a record under that key does it read the id-alone key of an
// imported record of the publication id, through the same chain, and DecideImportedLookup decides
// over the record found there. A sender that admission rejects has no key and is refused with
// ErrInvalidRequest. ErrReadBehind asks the caller for another lookup (FindAdmission).
//
// An Active lease stays Active for its generation, and one write commits all that a move or a recovery
// imported under it, so a lookup after a read of the lease finds every record that this version of the
// lease commits. LookupNew holds for that version alone: a recovery can commit an import onto a lease
// that is Active already, and the read can be an old one. AdmitSend therefore writes on that version.
func LookUpSend(ctx context.Context, bucket Bucket, lease RoleRecord, send SendIdentity) (SendLookup, error) {
	caller, _, ok := SendingCallerOf(send.Sender)
	if !ok {
		return SendLookup{}, fmt.Errorf("%w: the send has no verified sending caller", ErrInvalidRequest)
	}
	if send.At.IsZero() {
		return SendLookup{}, fmt.Errorf("%w: the lookup of a send has no time", ErrInvalidRequest)
	}
	info, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return SendLookup{}, err
	}
	own := SendKeyHash(caller.sending(), send.PublicationID)
	found, ok, err := findRecord(ctx, bucket, lease, own, send.At)
	switch {
	case err != nil:
		return SendLookup{}, err
	case ok:
		found.Step = LookupOwn
		return found, nil
	}
	fresh, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: info.Generation, IDHash: own})
	if err != nil {
		return SendLookup{}, err
	}
	imported, ok, err := findRecord(ctx, bucket, lease, ImportedKeyHash(send.PublicationID), send.At)
	switch {
	case err != nil:
		return SendLookup{}, err
	case !ok:
		return SendLookup{Step: LookupNew, Key: fresh, Lease: lease}, nil
	}
	step, err := DecideImportedLookup(*imported.Record.Send, send)
	switch {
	case err != nil:
		return SendLookup{}, err
	case step == LookupNew:
		return SendLookup{Step: LookupNew, Key: fresh, Lease: lease}, nil
	}
	imported.Step = step
	return imported, nil
}

func findRecord(ctx context.Context, bucket Bucket, lease RoleRecord, idHash string, now time.Time) (SendLookup, bool, error) {
	key, read, found, err := FindAdmission(ctx, bucket, lease, idHash, now)
	if err != nil || !found {
		return SendLookup{}, false, err
	}
	record, err := DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return SendLookup{}, false, err
	}
	return SendLookup{Key: key, Read: read, Record: record, Lease: lease}, true, nil
}

// DecideImportedLookup decides a send whose own key holds no record in any generation over
// imported, the record that the lookup found under the id-alone key of its publication id. It
// answers LookupImported only when three things hold: the publication digest over the send's stated
// sender and publication id, with the origin subject that imported keeps, equals the digest of
// imported's copy; the sending caller is a session authenticated as that stated sender, or Dispatch,
// the daemon or the operator; and imported's project is among the caller's current projects. A send
// that meets the first two and not the third is LookupRefused; any other send is LookupNew, and the
// imported record stays as it is. So an imported copy whose stated sender is empty answers only a
// trusted caller.
func DecideImportedLookup(imported SendRecord, send SendIdentity) (LookupStep, error) {
	caller, _, ok := SendingCallerOf(send.Sender)
	switch {
	case !ok:
		return "", fmt.Errorf("%w: the send has no verified sending caller", ErrInvalidRequest)
	case imported.Caller != nil || imported.Anchor == nil || imported.PublicationID != send.PublicationID:
		return "", fmt.Errorf("%w: the record is no imported record of publication %q", ErrInvalidRequest, send.PublicationID)
	}
	id := native.MsgIDPublicationID(send.PublicationID)
	sent, err := native.ComputePublicationDigest(send.StatedSender, id, imported.OriginSubject)
	if err != nil {
		return "", err
	}
	copied, err := native.ComputePublicationDigest(imported.StatedSender, id, imported.OriginSubject)
	if err != nil {
		return "", err
	}
	trusted := caller.Kind == CallerDispatch || caller.Kind == CallerDaemon || caller.Kind == CallerOperator
	authenticated := caller.Kind == CallerSession && caller.Session == imported.StatedSender
	switch {
	case sent != copied || !trusted && !authenticated:
		return LookupNew, nil
	case !visible(imported.Project, caller.Projects):
		return LookupRefused, nil
	}
	return LookupImported, nil
}

// FindAdmission finds the admission record of idHash for a retry served at now in the generation of
// lease: the record of that generation, or else of each earlier generation that the complete keys'
// from links name, in order. found is false when no generation of the chain holds a record that
// counts; a staged import counts once its role's lease commits it.
//
// In an earlier generation a SEND record counts only while it keeps a first answer (answersAt). A
// move carries every other record that a retry can need, so where none counts, the id is new: its
// answer window has ended, or its record was purged in the generation that served it. An answered
// record that is not finished counts there too, since a restored bucket can lack its newer version.
// now is zero only for a caller that asks who owns a copy, to which an answer's age means nothing.
//
// A get can come from a replica that lags, so absence needs a reading that is current: a not-found
// answer is confirmed at the leader, and a delete marker or a stage that does not count must reflect
// the stream up to lease's revision at least, or the answer is ErrReadBehind. An older one can miss
// the import that lease commits.
func FindAdmission(ctx context.Context, bucket Bucket, lease RoleRecord, idHash string, now time.Time) (key string, read Entry, found bool, err error) {
	role, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return "", Entry{}, false, err
	}
	for g := role.Generation; g > 0; {
		key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: g, IDHash: idHash})
		if err != nil {
			return "", Entry{}, false, err
		}
		read, ok, err := leaderRead(ctx, bucket, key)
		if err != nil {
			return "", Entry{}, false, err
		}
		if ok {
			record, err := DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return "", Entry{}, false, err
			}
			counts := true
			if send := record.Send; send != nil && (send.StagedBy != "" || send.StageDebt) {
				held := lease
				if g != role.Generation || send.Role != role.Role {
					if held, err = ReadRoleRecord(ctx, bucket, g, send.Role); err != nil {
						return "", Entry{}, false, err
					}
				}
				counts = ImportRecordEffective(held, *send)
			}
			if send := record.Send; send != nil && g != role.Generation && !send.answersAt(now) {
				counts = false
			}
			if counts {
				return key, read, true, nil
			}
		}
		if err := reflects(read, lease.Revision); err != nil {
			return "", Entry{}, false, err
		}
		completeKey, err := CompleteKey(g)
		if err != nil {
			return "", Entry{}, false, err
		}
		link, ok, err := leaderRead(ctx, bucket, completeKey)
		if err != nil || !ok {
			return "", Entry{}, false, err
		}
		complete, err := DecodeComplete(completeKey, link.Value)
		if err != nil {
			return "", Entry{}, false, err
		}
		g = complete.From
	}
	return "", Entry{}, false, nil
}

// reflects checks that a leaderRead shows the bucket at revision or later. The empty Entry is an
// absence that the leader confirmed after that revision was read.
func reflects(read Entry, revision uint64) error {
	if read.Key != "" && read.UpTo < revision {
		return fmt.Errorf("%w: %s was read up to %d, before %d", ErrReadBehind, read.Key, read.UpTo, revision)
	}
	return nil
}

func leaderRead(ctx context.Context, bucket Bucket, key string) (Entry, bool, error) {
	read, err := bucket.Get(ctx, key)
	switch {
	case err == nil:
		return read, !read.Deleted, nil
	case !errors.Is(err, ErrNotFound):
		return Entry{}, false, err
	}
	absent, err := bucket.Absent(ctx, key)
	switch {
	case err != nil:
		return Entry{}, false, err
	case absent:
		return Entry{}, false, nil
	}
	read, err = bucket.Get(ctx, key)
	if err != nil {
		return Entry{}, false, err
	}
	return read, !read.Deleted, nil
}

func openAction(r SendRecord) bool {
	return r.Path == PathAction && (r.State == SendUncertain || (r.State == SendAccepting && !r.Converted))
}

// UnavailableReason is the reason of an unavailable role send answer.
type UnavailableReason string

// The only reasons an unavailable answer carries. The two that name a full store are given only
// while legacyRoleRoute is false.
const (
	UnavailableRateLimited    UnavailableReason = "sender_rate_limited"
	UnavailableMoveFailed     UnavailableReason = "role_move_failed"
	UnavailableLeaseStoreFull UnavailableReason = "lease_store_full"
	UnavailableMailboxFull    UnavailableReason = "mailbox_full"
)

// SendCondition is what the role service reached for one send, the input of
// DecideRoleSendAnswer.
type SendCondition string

// The conditions of a send. ConditionMailboxFull and ConditionLeaseStoreFull are an accepted send's
// write that waits at a full ENVOY_MAILBOXES or envoy_role_leases; ConditionPending is a write that
// waits at a subject the stream does not capture, or a same-id retry over an open record;
// ConditionUnavailable is any other unavailable answer, with the wait its caller gives.
const (
	ConditionDelivered      SendCondition = "delivered"
	ConditionStored         SendCondition = "stored"
	ConditionRefused        SendCondition = "refused"
	ConditionRateLimited    SendCondition = "rate_limited"
	ConditionMoveFailed     SendCondition = "move_failed"
	ConditionMailboxFull    SendCondition = "mailbox_full"
	ConditionLeaseStoreFull SendCondition = "lease_store_full"
	ConditionPending        SendCondition = "pending"
	ConditionUnavailable    SendCondition = "unavailable"
)

// PendingRetryAfterMS is the retry_after_ms of an unavailable answer whose accepted send waits for a
// write, and of a same-id retry over an open record.
const PendingRetryAfterMS = 1000

// SendSituation is the input of DecideRoleSendAnswer: the condition, the refusal reason and the
// holder it names, the wait in milliseconds for a rate limit, a failed move or another unavailable
// answer, and the setting legacyRoleRoute.
type SendSituation struct {
	Condition       SendCondition
	Reason          RefusalReason
	Holder          *HolderSnapshot
	WaitMS          uint64
	LegacyRoleRoute bool
}

// RoleSendAnswer is the role send's answer that DecideRoleSendAnswer selects. The role service's wire
// type carries it; Reason is a RefusalReason with refused and an UnavailableReason, or empty, with
// unavailable, and RetryAfterMS is set only with unavailable.
type RoleSendAnswer struct {
	Outcome      Outcome
	Reason       string
	RetryAfterMS uint64
	Holder       *HolderSnapshot
}

// ErrInvalidSendSituation marks a SendSituation that DecideRoleSendAnswer cannot answer.
var ErrInvalidSendSituation = errors.New("rolelease: invalid send situation")

// DecideRoleSendAnswer selects the role send's answer for the situation s. It sets a reason with
// refused, and with unavailable only one of the four UnavailableReasons, the two that name a full
// store only while legacyRoleRoute is false; it sets retry_after_ms only with unavailable.
func DecideRoleSendAnswer(s SendSituation) (RoleSendAnswer, error) {
	invalid := func(format string, args ...any) (RoleSendAnswer, error) {
		return RoleSendAnswer{}, fmt.Errorf("%w: %s", ErrInvalidSendSituation, fmt.Sprintf(format, args...))
	}
	usesWait := s.Condition == ConditionRateLimited || s.Condition == ConditionMoveFailed || s.Condition == ConditionUnavailable
	if usesWait && s.WaitMS == 0 {
		return invalid("condition %q needs a wait", s.Condition)
	}
	if !usesWait && s.WaitMS != 0 {
		return invalid("condition %q takes no wait", s.Condition)
	}
	if s.Condition != ConditionRefused && s.Reason != "" {
		return invalid("condition %q takes no refusal reason", s.Condition)
	}
	if s.Condition != ConditionDelivered && s.Condition != ConditionRefused && s.Holder != nil {
		return invalid("condition %q names no holder", s.Condition)
	}
	switch s.Condition {
	case ConditionDelivered, ConditionStored, ConditionRefused:
		answer := SelectedAnswer{Outcome: Outcome(s.Condition), Reason: s.Reason, Holder: s.Holder}
		c := recordCheck{kind: KindAdmission}
		checkAnswer(&c, "answer", answer)
		if s.Holder != nil {
			holderFromWire(&c, "answer.holder", holderToWire(s.Holder))
		}
		if c.err != nil {
			return invalid("%v", c.err)
		}
		return RoleSendAnswer{Outcome: answer.Outcome, Reason: string(answer.Reason), Holder: answer.Holder}, nil
	case ConditionRateLimited:
		return unavailableAnswer(UnavailableRateLimited, s.WaitMS), nil
	case ConditionMoveFailed:
		return unavailableAnswer(UnavailableMoveFailed, s.WaitMS), nil
	case ConditionMailboxFull, ConditionLeaseStoreFull:
		if s.LegacyRoleRoute {
			return unavailableAnswer("", PendingRetryAfterMS), nil
		}
		return unavailableAnswer(UnavailableReason(s.Condition), PendingRetryAfterMS), nil
	case ConditionPending:
		return unavailableAnswer("", PendingRetryAfterMS), nil
	case ConditionUnavailable:
		return unavailableAnswer("", s.WaitMS), nil
	}
	return invalid("%q is no send condition", s.Condition)
}

func unavailableAnswer(reason UnavailableReason, retryAfterMS uint64) RoleSendAnswer {
	return RoleSendAnswer{Outcome: OutcomeUnavailable, Reason: string(reason), RetryAfterMS: retryAfterMS}
}
