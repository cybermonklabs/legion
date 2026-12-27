package rolelease

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SendRetry is a same-id SEND retry as the answer-from-record decision takes it: the retry's
// current projects, the condition that completing an accepting record reached ("" before the
// completion runs), and the settings and role state that decide a move's start. The record it
// answers from is the one that LookUpSend found for the retry's caller, so the decision compares no
// caller.
type SendRetry struct {
	Projects        []string
	Waiting         SendCondition
	LegacyRoleRoute bool
	FirstUseMoves   bool
	NoLease         bool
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

// RetryDecision is a same-id SEND retry's next step. Answer is set only for RetryAnswer, and
// Write only for RetryPersistAnswer. StartMove requests the role's first-use move.
type RetryDecision struct {
	Step      RetryStep
	Answer    RoleSendAnswer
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
// owed, since its notice may not be stored yet. The first authorized outcome decision
// returns RetryPersistAnswer with no outcome; its conditional write must commit before the caller
// reads and decides again. That commit issues the logical answer even if the physical reply waits
// or is lost. Later attempts reuse the winning anchor. A CONTROL record refuses the SEND.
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
	outcome := func(s SendSituation) (RetryDecision, error) {
		if !send.AnsweredAt.IsZero() {
			return answer(s)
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
	forbidden := send.State == SendRefused && send.Answer.Reason == ReasonForbiddenCaller
	switch {
	case !forbidden && !slices.Contains(retry.Projects, send.Project):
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
	case send.State == SendStored || send.State == SendSettled:
		if send.Answer != nil {
			return outcome(SendSituation{Condition: SendCondition(send.Answer.Outcome), Holder: send.Answer.Holder})
		}
		return outcome(SendSituation{Condition: ConditionStored})
	case send.State == SendEnded && send.Decision.Origin == LossRecovery && send.Decision.Owed:
		return answer(SendSituation{Condition: ConditionPending})
	}
	return outcome(SendSituation{Condition: ConditionRefused, Reason: send.Answer.Reason, Holder: send.Answer.Holder})
}

// SendIdentity is a send as its lookup takes it: its verified sender, its publication id and the
// stated sender that the shared stated-sender reader gives.
type SendIdentity struct {
	Sender        VerifiedSender
	PublicationID string
	StatedSender  string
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
// record there, or for LookupNew the send's own key in the serving generation and no record.
type SendLookup struct {
	Step   LookupStep
	Key    string
	Read   Entry
	Record AdmissionRecord
}

// LookUpSend looks a send up for the generation that serves it. It reads the key of the send's own
// verified sending caller and publication id, in that generation and then in each earlier one that
// the complete keys' from links name. Only where no generation holds a record under that key does
// it read the id-alone key of an imported record of the publication id, through the same chain, and
// DecideImportedLookup decides over the record found there. A sender that admission rejects has no
// key and is refused with ErrInvalidRequest.
func LookUpSend(ctx context.Context, bucket Bucket, generation uint64, send SendIdentity) (SendLookup, error) {
	caller, _, ok := SendingCallerOf(send.Sender)
	if !ok {
		return SendLookup{}, fmt.Errorf("%w: the send has no verified sending caller", ErrInvalidRequest)
	}
	own := SendKeyHash(caller.sending(), send.PublicationID)
	found, ok, err := findRecord(ctx, bucket, generation, own)
	switch {
	case err != nil:
		return SendLookup{}, err
	case ok:
		found.Step = LookupOwn
		return found, nil
	}
	fresh, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: generation, IDHash: own})
	if err != nil {
		return SendLookup{}, err
	}
	imported, ok, err := findRecord(ctx, bucket, generation, ImportedKeyHash(send.PublicationID))
	switch {
	case err != nil:
		return SendLookup{}, err
	case !ok:
		return SendLookup{Step: LookupNew, Key: fresh}, nil
	}
	step, err := DecideImportedLookup(*imported.Record.Send, send)
	switch {
	case err != nil:
		return SendLookup{}, err
	case step == LookupNew:
		return SendLookup{Step: LookupNew, Key: fresh}, nil
	}
	imported.Step = step
	return imported, nil
}

func findRecord(ctx context.Context, bucket Bucket, generation uint64, idHash string) (SendLookup, bool, error) {
	key, read, found, err := FindAdmission(ctx, bucket, generation, idHash)
	if err != nil || !found {
		return SendLookup{}, false, err
	}
	record, err := DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return SendLookup{}, false, err
	}
	return SendLookup{Key: key, Read: read, Record: record}, true, nil
}

// DecideImportedLookup decides a send whose own key holds no record in any generation over
// imported, the imported record of its publication id. It answers LookupImported only when three
// things hold: the publication digest over the send's stated sender and publication id, with the
// origin subject that imported keeps, equals the digest of imported's copy; the sending caller is a
// session authenticated as that stated sender, or Dispatch, the daemon or the operator; and
// imported's project is among the caller's current projects. A send that meets the first two and
// not the third is LookupRefused; any other send is LookupNew, and the imported record stays as it
// is. So an imported copy whose stated sender is empty answers only a trusted caller.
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
	case !slices.Contains(caller.Projects, imported.Project):
		return LookupRefused, nil
	}
	return LookupImported, nil
}

// FindAdmission finds the admission record of idHash for a retry served in generation: the record of
// that generation, or else of each earlier generation that the complete keys' from links name, in
// order. A not-found answer counts as absence only once the leader confirms it. found is false when
// no generation of the chain holds a record.
func FindAdmission(ctx context.Context, bucket Bucket, generation uint64, idHash string) (key string, read Entry, found bool, err error) {
	for g := generation; g > 0; {
		key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: g, IDHash: idHash})
		if err != nil {
			return "", Entry{}, false, err
		}
		read, ok, err := leaderRead(ctx, bucket, key)
		if err != nil {
			return "", Entry{}, false, err
		}
		if ok {
			return key, read, true, nil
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
