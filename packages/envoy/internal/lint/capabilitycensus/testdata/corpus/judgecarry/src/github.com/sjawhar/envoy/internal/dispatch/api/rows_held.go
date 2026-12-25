package api

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// heldNote counts a move's state; it answers no refusal.
func heldNote(state string) int {
	return len(state)
}

// heldBetweenProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-one-call-between
func heldBetweenProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldBetweenJudged carries the probe and calls laterPlanMove with the same argument, with another
// call between the two.
// corpus+: judgecarry/later-call-one-call-between
func heldBetweenJudged(state string) error {
	if err := heldBetweenProbe(state); err != nil {
		return err
	}
	_ = heldNote(state)
	if err := laterPlanMove(state); err != nil {
		return err
	}
	return nil
}

// heldAddressedProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-argument-addressed
func heldAddressedProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldAddressedJudged carries the probe and calls laterPlanMove next with the same argument, whose
// address it takes between the two.
// corpus+: judgecarry/later-call-argument-addressed
func heldAddressedJudged(state string) error {
	if err := heldAddressedProbe(state); err != nil {
		return err
	}
	kept := &state
	_ = kept
	if err := laterPlanMove(state); err != nil {
		return err
	}
	return nil
}

// heldMove is a move a probe and its plan read.
type heldMove struct {
	state string
}

// heldMovePlan refuses a bad move through laterMapper, as planBoardMove does.
func heldMovePlan(move heldMove) error {
	if _, err := laterPlan(move.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// heldFieldProbe drops the plan's error, which the tree's census table leaves to heldMovePlan
// (Translation.Later).
// corpus: judgecarry/later-call-operand-field-written
func heldFieldProbe(move heldMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldFieldJudged carries the probe of a move and calls heldMovePlan next with the same move, a
// field of which it writes between the two.
// corpus+: judgecarry/later-call-operand-field-written
func heldFieldJudged(state string) error {
	move := heldMove{state: state}
	if err := heldFieldProbe(move); err != nil {
		return err
	}
	move.state += "/moved"
	if err := heldMovePlan(move); err != nil {
		return err
	}
	return nil
}

// heldEarlierRefusal refuses a move the write refuses before it plans it, as
// refuseP0BeforeSettlement does.
func heldEarlierRefusal(state string) error {
	if state == "earlier" {
		return errorf(apicode.IssueClosed, "the issue is refused before its move is planned")
	}
	return heldDeeperRefusal(state)
}

// heldDeeperRefusal is a refusal heldEarlierRefusal makes through a call of its own.
func heldDeeperRefusal(state string) error {
	if state == "deeper" {
		return errorf(apicode.PreconditionFailed, "the issue is refused one call deeper")
	}
	return nil
}

// heldSplit splits an error into the refusal its caller holds and the failure it answers at once,
// as deferredRefusal does.
func heldSplit(err error) (refusal, failure error) {
	var refused *apiError
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

// heldProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with the code of the judge and the write that make both calls, and of what
// the write runs between them, pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held
func heldProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldWrite runs the probe and the earlier refusal of a closing move, then plans every move, as
// writeIssueAttempt runs probeEqualMove, refuseP0BeforeSettlement and planBoardMove.
// corpus+: judgecarry/admitted-later-call-held
func heldWrite(state string) error {
	if state == "closing" {
		if err := heldProbe(state); err != nil {
			return err
		}
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return laterPlanMove(state)
}

// heldJudged carries the probe of a closing move, makes laterPlanMove next and holds its answer past
// the earlier refusal, to return it where the write answers it, as judgeIssueWrite holds
// planBoardMove's.
// corpus+: judgecarry/admitted-later-call-held
func heldJudged(state string) error {
	if state == "closing" {
		if err := heldProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldFailureProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with the code of the functions that make both calls, and of what the write
// runs between them, pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldFailureWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureWrite(state string) error {
	if state == "closing" {
		if err := heldFailureProbe(state); err != nil {
			return err
		}
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return laterPlanMove(state)
}

// heldFailureJudged holds the plan's refusal past the earlier refusal, as heldJudged does, and
// answers at once a failure of the plan that is no refusal (heldSplit).
// corpus+: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureJudged(state string) error {
	if state == "closing" {
		if err := heldFailureProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if _, failure := heldSplit(held); failure != nil {
		return failure
	}
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// pinnedMove is a move a write hands its predicates through a pointer, with the labels it carries,
// as writeIssueAttempt hands call.
type pinnedMove struct {
	state  string
	labels []string
}

// pinnedPlan refuses a bad move through laterMapper, as planBoardMove does.
func pinnedPlan(move *pinnedMove) error {
	if _, err := laterPlan(move.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// pinnedRefusal refuses a move the write refuses before it plans it, handed the move, as
// refuseUnauthorizedCloseBeforeSettlement is handed call.
func pinnedRefusal(move *pinnedMove) error {
	if move.state == "earlier" {
		return errorf(apicode.IssueClosed, "the issue is refused before its move is planned")
	}
	return pinnedDeeper(move)
}

// pinnedDeeper is a refusal pinnedRefusal makes through a call of its own, handed the move.
func pinnedDeeper(move *pinnedMove) error {
	if move.state == "deeper" {
		return errorf(apicode.PreconditionFailed, "the issue is refused one call deeper")
	}
	return nil
}

// pinnedLabelled counts labels a write copied from a move, which share the move's memory.
func pinnedLabelled(labels []string) int {
	return len(labels)
}

// pinnedNoted measures a move's state, a string, through which no callee can write.
func pinnedNoted(state string) int {
	return len(state)
}

// pinnedCount is a value no reference of a pinnedMove's types can reach.
type pinnedCount struct {
	n *int
}

// pinnedCounted reads a count, which shares no memory with a move.
func pinnedCounted(count *pinnedCount) int {
	if count.n == nil {
		return 0
	}
	return *count.n
}

// reachProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with the code of each function the write hands a value that can share
// memory with the move pinned (Translation.Holds): the earlier refusal, its call one deeper, and
// the count of the labels the write copied from the move, but neither the state's measure nor the
// count's read.
// corpus: judgecarry/admitted-later-call-held-pins
func reachProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// reachWrite runs the probe and the earlier refusal of a closing move, hands the move's labels,
// its state and a count of its own to calls of their own, then plans every move.
// corpus+: judgecarry/admitted-later-call-held-pins
func reachWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := reachProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
		labels := move.labels
		pinnedLabelled(labels)
		pinnedNoted(move.state)
		pinnedCounted(&pinnedCount{})
	}
	return pinnedPlan(move)
}

// reachJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/admitted-later-call-held-pins
func reachJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := reachProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldPinProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with a pin in its Holds of the code of the earlier refusal from before an
// edit that moved it.
// corpus: judgecarry/later-held-write-pin-moved
func heldPinProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldPinWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/later-held-write-pin-moved
func heldPinWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := heldPinProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// heldPinJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/later-held-write-pin-moved
func heldPinJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := heldPinProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldDeeperProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with a pin in its Holds of the code of the refusal the earlier refusal
// makes one call deeper from before an edit that moved it.
// corpus: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldDeeperWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := heldDeeperProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// heldDeeperJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := heldDeeperProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldEarlyProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with a pin in its Holds of the code of heldEarlyJudged from before its
// check moved.
// corpus: judgecarry/later-held-check-earlier
func heldEarlyProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldEarlyJudged holds the plan's answer as heldJudged does, but returns it one refusal earlier
// than the write answers it: before the earlier refusal.
// corpus+: judgecarry/later-held-check-earlier
func heldEarlyJudged(state string) error {
	if state == "closing" {
		if err := heldEarlyProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if held != nil {
		return held
	}
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return nil
}

// heldReassignedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-reassigned
func heldReassignedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldReassignedJudged makes laterDroppedPlanMove next after the probe and holds its answer, which
// it assigns again before its check.
// corpus+: judgecarry/later-held-reassigned
func heldReassignedJudged(state string) error {
	if err := heldReassignedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "again" {
		held = nil
	}
	if held != nil {
		return held
	}
	return nil
}

// heldUnreturnedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-unreturned
func heldUnreturnedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldUnreturnedJudged makes laterDroppedPlanMove next after the probe and answers a failure of it
// at once, but no check further on returns its refusal: it ends on the earlier refusal's answer.
// corpus+: judgecarry/later-held-unreturned
func heldUnreturnedJudged(state string) error {
	if err := heldUnreturnedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if _, failure := heldSplit(held); failure != nil {
		return failure
	}
	return heldEarlierRefusal(state)
}

// heldBranchProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-check-in-branch
func heldBranchProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldBranchJudged makes laterDroppedPlanMove next after the probe and holds its answer, which only
// a branch checks.
// corpus+: judgecarry/later-held-check-in-branch
func heldBranchJudged(state string) error {
	if err := heldBranchProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "branch" {
		if held != nil {
			return held
		}
	}
	return nil
}

// heldAllowedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-allowed-return
func heldAllowedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldAllowedJudged makes laterDroppedPlanMove next after the probe and holds its answer, past a
// return of no error before its check.
// corpus+: judgecarry/later-held-allowed-return
func heldAllowedJudged(state string) error {
	if err := heldAllowedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "allowed" {
		return nil
	}
	if held != nil {
		return held
	}
	return nil
}

// wholeProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), and holds the earlier refusal with every function beneath it by one reason
// (Translation.Whole) in place of a pin of each.
// corpus: judgecarry/admitted-later-call-whole-hold
func wholeProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// wholeWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/admitted-later-call-whole-hold
func wholeWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := wholeProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// wholeJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/admitted-later-call-whole-hold
func wholeJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := wholeProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// wholeWritesProbe is wholeProbe, where the function the census table holds whole marks the
// move's state one call beneath it, which pinnedPlan reads: no reason can hold that.
// corpus: judgecarry/later-whole-hold-writes-into-the-later-operand
func wholeWritesProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-whole-hold-writes-into-the-later-operand
func wholeWritesWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := wholeWritesProbe(move); err != nil {
			return err
		}
		if err := stateRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-whole-hold-writes-into-the-later-operand
func wholeWritesJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := wholeWritesProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := stateRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// stateRefusal marks the move's state, then refuses it as pinnedRefusal does.
// corpus+: judgecarry/later-whole-hold-writes-into-the-later-operand
func stateRefusal(move *pinnedMove) error {
	markState(move)
	return pinnedRefusal(move)
}

// markState writes into the move's state.
// corpus+: judgecarry/later-whole-hold-writes-into-the-later-operand
func markState(move *pinnedMove) {
	move.state = "planned"
}

// wholeUnreadProbe is wholeProbe, where the function the census table holds whole trims the
// move's labels one call beneath it, which neither pinnedPlan nor a function beneath it reads.
// corpus: judgecarry/admitted-later-whole-hold-writes-an-unread-field
func wholeUnreadProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/admitted-later-whole-hold-writes-an-unread-field
func wholeUnreadWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := wholeUnreadProbe(move); err != nil {
			return err
		}
		if err := labelRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/admitted-later-whole-hold-writes-an-unread-field
func wholeUnreadJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := wholeUnreadProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := labelRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// labelRefusal trims the move's labels, then refuses it as pinnedRefusal does.
// corpus+: judgecarry/admitted-later-whole-hold-writes-an-unread-field
func labelRefusal(move *pinnedMove) error {
	trimLabels(move)
	return pinnedRefusal(move)
}

// trimLabels writes into the move's labels.
// corpus+: judgecarry/admitted-later-whole-hold-writes-an-unread-field
func trimLabels(move *pinnedMove) {
	move.labels = move.labels[:0]
}

// wholeMovedProbe is wholeProbe, with the hash of the code beneath the whole-held function pinned
// from before an edit of it.
// corpus: judgecarry/later-whole-hold-beneath-moved
func wholeMovedProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-whole-hold-beneath-moved
func wholeMovedWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := wholeMovedProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-whole-hold-beneath-moved
func wholeMovedJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := wholeMovedProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}
