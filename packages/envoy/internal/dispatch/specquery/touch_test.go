package specquery_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (f *fixture) touch(kind, id string) {
	f.t.Helper()
	if err := f.commit(func(tx pgx.Tx) error { return specquery.Touch(f.ctx, tx, []string{kind}, []string{id}) }); err != nil {
		f.t.Fatalf("touch %s/%s: %v", kind, id, err)
	}
}

func (f *fixture) comment(issue string) string {
	f.t.Helper()
	var id string
	if err := f.database.Pool.QueryRow(f.ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Another word.') returning id::text
	`, issue).Scan(&id); err != nil {
		f.t.Fatalf("create a comment on %s: %v", issue, err)
	}
	return id
}

func TestATouchOfANodesParentAdvancesTheRevisionAndLeavesTheDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.requirement(graphstore.StateSettled, person)
	settled := f.answer(f.issue(1))
	requireHead(t, f, "a settled requirement under the comment", 1, settled)
	f.touch(graphstore.KindComment, f.source)
	requireHead(t, f, "a touch of the comment the requirement stands under", 2, settled)
	f.touch(graphstore.KindComment, f.comment(f.issue(1)))
	requireHead(t, f, "a touch of a comment no node stands under", 2, settled)
	f.touch(graphstore.KindComment, f.comment(f.issue(2)))
	if _, found, err := specquery.ReadHead(f.ctx, f.database.Pool, f.issue(2)); err != nil || found {
		t.Fatalf("a touch of a comment of an issue with no requirement made its head (found %v, err %v): only a write of a requirement or a check makes one", found, err)
	}
}

func TestAWriteIntoARequirementAdvancesItsRevisionAndLeavesTheDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	settled := f.answer(f.issue(1))
	block := f.node("block", specProject+"/plan#a", graphstore.StateLive, person)
	if err := f.write([]graphstore.Node{block}, []graphstore.Tuple{
		f.tuple(block.Kind, block.ID, "shaped", graphstore.KindRequirement, requirement, person),
	}); err != nil {
		t.Fatalf("write a block that shaped the requirement: %v", err)
	}
	requireHead(t, f, "a write of a tuple into the requirement (graphstore.Write)", 2, settled)
	decision := f.node("block", specProject+"/plan#b", graphstore.StateLive, person)
	if err := f.commit(func(tx pgx.Tx) error {
		return store.RunWrite(f.ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, graphstore.PlanUncaused([]graphstore.Node{decision}, []graphstore.Tuple{
				f.tuple(decision.Kind, decision.ID, "shaped", graphstore.KindRequirement, requirement, person),
			}))
			return nil
		})
	}); err != nil {
		t.Fatalf("queue a block that shaped the requirement: %v", err)
	}
	requireHead(t, f, "a write of a tuple into the requirement (graphstore.QueueNodes)", 3, settled)
}

func TestAWriteOfAConstraintAdvancesTheRevisionOfARequirementUnderIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	constraint := f.node(graphstore.KindConstraint, uuid.NewString(), graphstore.StateLive, person)
	constraint.Attributes = graphstore.ConstraintAttributes{Standard: "Keep each write in order."}
	if err := f.write([]graphstore.Node{constraint}, []graphstore.Tuple{
		f.tuple(constraint.Kind, constraint.ID, graphstore.TuplePartOf, graphstore.KindIssue, f.issue(1), person),
	}); err != nil {
		t.Fatalf("write a constraint of the issue: %v", err)
	}
	id := uuid.NewString()
	nodes, tuples := f.requirementWrite(id, graphstore.StateSettled, person)
	tuples[1] = f.tuple(graphstore.KindRequirement, id, graphstore.TuplePartOf, graphstore.KindConstraint, constraint.ID, person)
	if err := f.write(nodes, tuples); err != nil {
		t.Fatalf("write a requirement under the constraint: %v", err)
	}
	settled := f.answer(f.issue(1))
	requireHead(t, f, "a settled requirement under the constraint", 1, settled)
	if err := f.write(nil, []graphstore.Tuple{
		f.tuple(constraint.Kind, constraint.ID, graphstore.AttributeStandard, graphstore.KindValue, "Keep every write in order.", person),
	}); err != nil {
		t.Fatalf("write the constraint's standard: %v", err)
	}
	requireHead(t, f, "a write of the constraint", 2, settled)
}
