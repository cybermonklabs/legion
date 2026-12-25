package api

import "context"

type handBasis struct {
	name   *string
	labels *[]string
}

// newHandBasis makes a basis whose every reference it makes itself, as newCloseBasisEdit does.
// corpus+: judgecarry/admitted-later-call-handed
func newHandBasis(name *string, count int) *handBasis {
	basis := &handBasis{}
	if name != nil {
		basis.name = new(*name)
	}
	labels := make([]string, count)
	basis.labels = &labels
	return basis
}

// handBasisOf returns a basis that holds its input's pointer.
// corpus+: judgecarry/later-handed-builder-returns-an-input-pointer
func handBasisOf(labels *[]string) *handBasis {
	return &handBasis{labels: labels}
}

// handCheck refuses a basis that names nothing, as readCloseChecks refuses what it reads.
// corpus+: judgecarry/admitted-later-call-handed
func handCheck(ctx context.Context, state string, basis *handBasis) error {
	if basis == nil || basis.name == nil {
		return pinnedRefusal(&pinnedMove{state: state})
	}
	return nil
}

// handMoveCheck refuses a move with no labels.
// corpus+: judgecarry/later-handed-the-later-operand
func handMoveCheck(ctx context.Context, move *pinnedMove) error {
	if move.labels == nil {
		return pinnedRefusal(&pinnedMove{state: move.state})
	}
	return nil
}

// handOwnCheck refuses a move with no labels, as its own method.
// corpus+: judgecarry/later-handed-a-receiver-the-later-call-holds
func (move *pinnedMove) handOwnCheck(ctx context.Context) error {
	if move.labels == nil {
		return pinnedRefusal(&pinnedMove{state: move.state})
	}
	return nil
}

// handProbe drops the plan's error, which the tree's census table leaves to pinnedPlan, and the
// write hands the check between it and the plan ctx, a string and a basis newHandBasis makes.
// corpus: judgecarry/admitted-later-call-handed
func handProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/admitted-later-call-handed
func handWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handProbe(move); err != nil {
			return err
		}
		basis := newHandBasis(&move.state, len(move.labels))
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/admitted-later-call-handed
func handJudged(ctx context.Context, state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := handCheck(ctx, state, newHandBasis(&state, 0)); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// handInputProbe is handProbe, where the basis the check is handed holds the move's labels.
// corpus: judgecarry/later-handed-builder-returns-an-input-pointer
func handInputProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-builder-returns-an-input-pointer
func handInputWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handInputProbe(move); err != nil {
			return err
		}
		basis := handBasisOf(&move.labels)
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-builder-returns-an-input-pointer
func handInputJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handInputProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// handOperandProbe is handProbe, where the check is handed the plan's own move.
// corpus: judgecarry/later-handed-the-later-operand
func handOperandProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-the-later-operand
func handOperandWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handOperandProbe(move); err != nil {
			return err
		}
		if err := handMoveCheck(ctx, move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-the-later-operand
func handOperandJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handOperandProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// handReceiverProbe is handProbe, where the check is a method of the plan's own move.
// corpus: judgecarry/later-handed-a-receiver-the-later-call-holds
func handReceiverProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-a-receiver-the-later-call-holds
func handReceiverWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handReceiverProbe(move); err != nil {
			return err
		}
		if err := move.handOwnCheck(ctx); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-a-receiver-the-later-call-holds
func handReceiverJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handReceiverProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// handWrittenProbe is handProbe, where the write stores the move's labels into the basis between
// its build and the hand-off.
// corpus: judgecarry/later-handed-a-written-builder-value
func handWrittenProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-a-written-builder-value
func handWrittenWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handWrittenProbe(move); err != nil {
			return err
		}
		basis := newHandBasis(&move.state, 0)
		basis.labels = &move.labels
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-a-written-builder-value
func handWrittenJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handWrittenProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

func (basis *handBasis) keep() {}

func pairBasis(labels *[]string) (*handBasis, bool) {
	return &handBasis{labels: labels}, labels != nil
}

func pairName(state string) (string, bool) {
	return state, state != ""
}

// pairedBasis takes its basis as one of two results of a call it does not read.
// corpus+: judgecarry/later-handed-builder-takes-a-call-result
func pairedBasis(labels *[]string) *handBasis {
	basis, ok := pairBasis(labels)
	if !ok {
		return nil
	}
	return basis
}

// rangedBasis returns a basis it takes from what it ranges over.
// corpus+: judgecarry/later-handed-builder-ranges-over-its-input
func rangedBasis(given []*handBasis) *handBasis {
	for _, each := range given {
		if each != nil {
			return each
		}
	}
	return nil
}

// keptBasis hands the basis it makes to a method before it returns it.
// corpus+: judgecarry/later-handed-builder-hands-its-value-as-a-receiver
func keptBasis() *handBasis {
	basis := &handBasis{}
	basis.keep()
	return basis
}

// namedBasis takes a name, which holds no reference, as one of two results of a call.
// corpus+: judgecarry/admitted-later-handed-builder-takes-a-plain-call-result
func namedBasis(state string) *handBasis {
	name, ok := pairName(state)
	if !ok {
		return nil
	}
	return &handBasis{name: new(name)}
}

// corpus: judgecarry/later-handed-builder-takes-a-call-result
func handPairedProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-builder-takes-a-call-result
func handPairedWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handPairedProbe(move); err != nil {
			return err
		}
		basis := pairedBasis(&move.labels)
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-builder-takes-a-call-result
func handPairedJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handPairedProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus: judgecarry/later-handed-builder-ranges-over-its-input
func handRangedProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-builder-ranges-over-its-input
func handRangedWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handRangedProbe(move); err != nil {
			return err
		}
		basis := rangedBasis([]*handBasis{{labels: &move.labels}})
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-builder-ranges-over-its-input
func handRangedJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handRangedProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus: judgecarry/later-handed-builder-hands-its-value-as-a-receiver
func handKeptProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/later-handed-builder-hands-its-value-as-a-receiver
func handKeptWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handKeptProbe(move); err != nil {
			return err
		}
		basis := keptBasis()
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/later-handed-builder-hands-its-value-as-a-receiver
func handKeptJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handKeptProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus: judgecarry/admitted-later-handed-builder-takes-a-plain-call-result
func handNamedProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// corpus+: judgecarry/admitted-later-handed-builder-takes-a-plain-call-result
func handNamedWrite(ctx context.Context, move *pinnedMove) error {
	if move.state == "closing" {
		if err := handNamedProbe(move); err != nil {
			return err
		}
		basis := namedBasis(move.state)
		if err := handCheck(ctx, move.state, basis); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// corpus+: judgecarry/admitted-later-handed-builder-takes-a-plain-call-result
func handNamedJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := handNamedProbe(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}
