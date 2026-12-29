package cievents

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
)

// outboxFailuresInARow is how many subjects' publishes in a row may fail before a replay publishes
// no more stored answers.
const outboxFailuresInARow = 3

// outboxEffect is what a stored answer does to the claim of its read.
type outboxEffect string

const outboxKeep outboxEffect = "keep"

// storeAnswers stores nothing yet (red stub).
func (s *RepairStep) storeAnswers(ctx context.Context, d receiptDebt, gen, boundary int64, subject string,
	inputs []contracts.RepairInput, effect outboxEffect) ([]string, error) {
	_, _, _, _, _, _ = ctx, d, gen, boundary, subject, effect
	ids := make([]string, len(inputs))
	for i, in := range inputs {
		ids[i] = contracts.RepairMessageID(in)
	}
	return ids, nil
}

// publishOutbox publishes nothing yet (red stub).
func (s *RepairStep) publishOutbox(ctx context.Context) (int64, error) {
	_ = ctx
	return 0, nil
}
