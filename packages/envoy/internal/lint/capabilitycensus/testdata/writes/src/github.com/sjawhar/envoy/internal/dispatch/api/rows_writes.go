package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// judgeSteps names a rule at-call for each step: the write records the step through a method
// expression, or audits it through a function. ruleAtCallOf stores its rule for the answer, so the
// check runs neither; it runs stepDetail, an argument the call evaluates.
func (s *server) judgeSteps(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if step.key == "" {
		return ruleAtCallOf(apicode.TargetNotFound, "the write records the step", (*server).recordStep), nil
	}
	return ruleAtCallOf(apicode.PreconditionFailed, s.stepDetail(ctx, step.key), auditStep), nil
}

// recordStep is a rule the write runs, which writes.
func (s *server) recordStep(ctx context.Context, step ruleStep) error {
	if step.key == "gone" {
		return errorf(apicode.TargetNotFound, "no step %s", step.key)
	}
	_, err := sharedPool.Exec(ctx, `update steps set recorded_at = now() where key = $1`, step.key)
	return err
}

// auditStep is a rule the write runs, which writes.
func auditStep(ctx context.Context, key string) error {
	if key == "held" {
		return errorf(apicode.PreconditionFailed, "step %s is held", key)
	}
	_, err := sharedPool.Exec(ctx, `insert into step_audits (key) values ($1)`, key)
	return err
}

// stepDetail is the words of a rule at-call, which the check computes: its write is the check's.
func (s *server) stepDetail(ctx context.Context, key string) string {
	if _, err := sharedPool.Exec(ctx, `update step_details set read_at = now() where key = $1`, key); err != nil {
		return "the write audits the step"
	}
	return "the write audits the step " + key
}

// judgeCommentWrite hands a function to a call other than ruleAtCallOf, which may run it: its
// write is the check's.
func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, s.afterStep(ctx, rangedKey(step.key), auditComment)
}

func (s *server) afterStep(ctx context.Context, key string, run func(context.Context, string) error) error {
	return run(ctx, key)
}

func auditComment(ctx context.Context, key string) error {
	_, err := sharedPool.Exec(ctx, `insert into comment_audits (key) values ($1)`, key)
	return err
}

// judgeDraftTransaction sends statements that start with a comment, on the pool and on the
// check's transaction.
func (s *server) judgeDraftTransaction(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := readCommentedDraft(ctx, step.key); err != nil {
		return nil, err
	}
	if err := readNestedCommentDraft(ctx, step.key); err != nil {
		return nil, err
	}
	if err := touchCommentedDraft(ctx, step.key); err != nil {
		return nil, err
	}
	if err := commitCommented(ctx, q); err != nil {
		return nil, err
	}
	return nil, readLineCommentDraft(ctx, step.key)
}

// A read on the pool whose SQL starts with a block comment: a read.
func readCommentedDraft(ctx context.Context, key string) error {
	var held bool
	return sharedPool.QueryRow(ctx, `/* drafts: whether the step's draft is held */ select exists (select 1 from drafts where key = $1)`, key).Scan(&held)
}

// A read on the pool whose SQL starts with a nested block comment, which Postgres ends at its
// outer end: a read.
func readNestedCommentDraft(ctx context.Context, key string) error {
	var held bool
	return sharedPool.QueryRow(ctx, `/* drafts /* by key */ held */ with draft as (select key from drafts where key = $1) select exists (select 1 from draft)`, key).Scan(&held)
}

// A write on the pool behind a block comment: a write.
func touchCommentedDraft(ctx context.Context, key string) error {
	_, err := sharedPool.Exec(ctx, `/* drafts: the draft's last look */ update drafts set seen_at = now() where key = $1`, key)
	return err
}

// A commit on the check's transaction behind a block comment: it ends the transaction.
func commitCommented(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `/* drafts: end the check */ commit`)
	return err
}

// A read on the pool behind a line comment, whose end the collapsed SQL no longer holds: the
// census cannot read it.
func readLineCommentDraft(ctx context.Context, key string) error {
	var held bool
	return sharedPool.QueryRow(ctx, "-- drafts: whether the draft is held\nselect exists (select 1 from drafts where key = $1)", key).Scan(&held)
}
