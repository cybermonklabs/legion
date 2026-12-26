package graphstore

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func sourceAsk(t *testing.T, r pointerFixture, issue string, answered bool) string {
	t.Helper()
	const author = `{"kind":"session","id":"source-agent"}`
	id := uuid.NewString()
	statement := `insert into asks(id, issue_key, author, question, state, answer)
		values ($1, $2, $3, 'How many rows are required?', $4, $5)`
	state := "open"
	var answer *string
	if answered {
		state = "answered"
		value := `{"user":"alice","text":"Ten rows","at":"2026-01-01T00:00:00Z"}`
		answer = &value
	}
	if _, err := r.database.Pool.Exec(t.Context(), statement, id, issue, author, state, answer); err != nil {
		t.Fatal(err)
	}
	writeInOneTransaction(t, t.Context(), r.database.Pool, []Node{pointerNode(KindAsk, id)}, nil, "record the ask node")
	return id
}

func writeSourceBoundRequirement(t *testing.T, r pointerFixture, key, id, kind, parent string) error {
	t.Helper()
	ctx := t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	node := pointerNode("requirement", id)
	node.State = StateProposed
	tuples := []Tuple{
		pointerTuple(node.Kind, id, "of_issue", KindIssue, key),
		pointerTuple(node.Kind, id, TuplePartOf, kind, parent),
	}
	if err := Write(ctx, tx, []Node{node}, tuples); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestTheStoreRefusesAParentWithNoPersonsWord(t *testing.T) {
	r := newPointerFixture(t)
	pointerSpec(t, t.Context(), r.database, pointerProject, "PTR-2", 2, "A different issue")
	foreign := sourceAsk(t, r, "PTR-2", true)
	unanswered := sourceAsk(t, r, pointerIssue, false)
	agent := sourceComment(t, r, "", model.Actor{Kind: "session", ID: "source-agent"})
	if _, err := r.database.Pool.Exec(t.Context(), `update graph_nodes set visibility='author' where kind='constraint' and id=$1`, constraintHeld); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []struct{ kind, id string }{
		{KindComment, agent}, {KindAsk, unanswered}, {KindConstraint, constraintHeld},
		{KindAsk, foreign}, {blockKind, r.paragraph}, {KindLens, lensTradeOff}, {KindIssue, pointerIssue},
	} {
		t.Run(parent.kind+"/"+parent.id, func(t *testing.T) {
			id := uuid.NewString()
			var refusal *NeedsSourceError
			if err := writeSourceBoundRequirement(t, r, pointerIssue, id, parent.kind, parent.id); !errors.As(err, &refusal) {
				t.Fatalf("parent %s/%s returned %v, want NeedsSourceError", parent.kind, parent.id, err)
			}
			requireNoNode(t, t.Context(), r.database, "requirement", id)
		})
	}
}

func sourceComment(t *testing.T, r pointerFixture, reply string, actor model.Actor) string {
	t.Helper()
	ctx := t.Context()
	id := uuid.NewString()
	if _, err := r.database.Pool.Exec(ctx, `insert into comments(id, issue_key, author, body, reply_to)
		values ($1, $2, $3, 'Count the rows', nullif($4, '')::uuid)`, id, pointerIssue, actor, reply); err != nil {
		t.Fatal(err)
	}
	node, tuples := CommentFacts(nil, id, actor, pointerAt, NoEvent, "", "", pointerProject, nil)
	authors, facts, _ := AuthorFacts(KindComment, id, actor, pointerAt, NoEvent)
	writeInOneTransaction(t, ctx, r.database.Pool, append(authors, node), append(tuples, facts...), "record conversation authorship")
	return id
}

func TestAnAgentCommentAPersonRepliedToLicenses(t *testing.T) {
	r := newPointerFixture(t)
	parent := sourceComment(t, r, "", model.Actor{Kind: "session", ID: "source-agent"})
	_ = sourceComment(t, r, parent, model.Actor{Kind: "user", ID: "alice"})
	if err := writeSourceBoundRequirement(t, r, pointerIssue, uuid.NewString(), KindComment, parent); err != nil {
		t.Fatalf("an agent comment with a person's reply licenses a requirement: %v", err)
	}
}

func TestALaterRemovedParentLeavesTheNodeMarked(t *testing.T) {
	r := newPointerFixture(t)
	parent := sourceComment(t, r, "", model.Actor{Kind: "user", ID: "alice"})
	id := uuid.NewString()
	if err := writeSourceBoundRequirement(t, r, pointerIssue, id, KindComment, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := r.database.Pool.Exec(t.Context(), `update comments set deleted_at = clock_timestamp() where id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	placement, err := CurrentOut(t.Context(), r.database.Pool, "requirement", id, []string{TuplePartOf})
	if err != nil || len(placement) != 1 || placement[0].ToID != parent {
		t.Fatalf("deleting a source discarded or moved its child's placement: %v (%v)", placement, err)
	}
	present, err := ConversationSourcePresent(t.Context(), r.database.Pool, KindComment, parent)
	if err != nil || present {
		t.Fatalf("removed source reads present=%t, error=%v", present, err)
	}
}

func TestAnAbsentParentIsRefused(t *testing.T) {
	r := newPointerFixture(t)
	var refusal *NeedsSourceError
	id := uuid.NewString()
	if err := writeSourceBoundRequirement(t, r, pointerIssue, id, KindComment, uuid.NewString()); !errors.As(err, &refusal) {
		t.Fatalf("absent parent returned %v, want NeedsSourceError", err)
	}
	requireNoNode(t, t.Context(), r.database, "requirement", id)
}

func TestAnotherWriterCannotPlaceARequirementAroundTheRule(t *testing.T) {
	r := newPointerFixture(t)
	parent := sourceAsk(t, r, pointerIssue, true)
	id := uuid.NewString()
	if err := writeSourceBoundRequirement(t, r, pointerIssue, id, KindAsk, parent); err != nil {
		t.Fatal(err)
	}
	var refusal *NeedsSourceError
	if err := writeSourceBoundRequirement(t, r, pointerIssue, id, KindLens, lensTradeOff); !errors.As(err, &refusal) {
		t.Fatalf("direct writer bypass returned %v, want NeedsSourceError", err)
	}
	placement, err := CurrentOut(t.Context(), r.database.Pool, "requirement", id, []string{TuplePartOf})
	if err != nil || len(placement) != 1 || placement[0].ToID != parent {
		t.Fatalf("refused direct move left placements %v, error %v", placement, err)
	}
}
