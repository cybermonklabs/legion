package rolelease

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// CallerMatch is the result of the answer-from-record caller compare: whether a same-id retry's
// verified sending caller is one that the record admits, a record that keeps no verified sending
// caller included. The role service computes it and the decision takes it as given.
type CallerMatch string

// The two results of the caller compare.
const (
	CallerAdmitted   CallerMatch = "admitted"
	CallerMismatched CallerMatch = "mismatched"
)

// SendRetry is a same-id SEND retry as the answer-from-record decision takes it: the caller
// compare's result, the retry's current projects, the condition that completing an accepting record
// reached ("" before the completion runs), and the settings and role state that decide a move's
// start.
type SendRetry struct {
	Caller          CallerMatch
	Projects        []string
	Waiting         SendCondition
	LegacyRoleRoute bool
	FirstUseMoves   bool
	NoLease         bool
}

// RetryStep is what a same-id SEND retry does.
type RetryStep string

// Answer answers from the record and writes nothing; Complete completes an accepting record from
// its leader-stored copy, after which the retry is decided again.
const (
	RetryAnswer   RetryStep = "answer"
	RetryComplete RetryStep = "complete"
)

// RetryDecision is the answer-from-record decision of a same-id SEND retry: its step, the answer
// for RetryAnswer, and whether the retry starts the role's move.
type RetryDecision struct {
	Step      RetryStep
	Answer    RoleSendAnswer
	StartMove bool
}

// AnswerSendRetry decides a same-id SEND retry over record, keeping the record's persistence state
// apart from its wire answer. A caller that the record does not admit is refused sender_mismatch,
// and the record's caller without the record's project forbidden_caller; neither names the
// record's outcome, holder or sequence. An open legacy action or an uncertain record answers
// unavailable with PendingRetryAfterMS, executes nothing, and starts the role's move while
// firstUseMoves is true and the role has no lease. An accepting record is completed from its copy
// first, and answers unavailable only while that completion waits. A stored or settled record
// answers its selected answer and holder when it holds one, and stored otherwise; a refused or
// ended record answers its refusal. A CONTROL record refuses the SEND.
func AnswerSendRetry(record AdmissionRecord, retry SendRetry) (RetryDecision, error) {
	if record.Send == nil {
		return RetryDecision{}, fmt.Errorf("%w: a SEND reuses the id of a CONTROL", ErrAdmissionReuse)
	}
	send := *record.Send
	answer := func(s SendSituation) (RetryDecision, error) {
		a, err := DecideRoleSendAnswer(s)
		return RetryDecision{Step: RetryAnswer, Answer: a}, err
	}
	switch {
	case retry.Caller != CallerAdmitted:
		return answer(SendSituation{Condition: ConditionRefused, Reason: ReasonSenderMismatch})
	case !slices.Contains(retry.Projects, send.Project):
		return answer(SendSituation{Condition: ConditionRefused, Reason: ReasonForbiddenCaller})
	}
	switch {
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
			return answer(SendSituation{Condition: SendCondition(send.Answer.Outcome), Holder: send.Answer.Holder})
		}
		return answer(SendSituation{Condition: ConditionStored})
	}
	return answer(SendSituation{Condition: ConditionRefused, Reason: send.Answer.Reason, Holder: send.Answer.Holder})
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
	return r.Path == PathAction && (r.State == SendUncertain || (r.State == SendAccepting && !r.Converted()))
}
