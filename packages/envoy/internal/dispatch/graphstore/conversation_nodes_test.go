package graphstore

import (
	"errors"
	"testing"
	"time"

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
	node := pointerNode(KindRequirement, id)
	node.State = StateProposed
	return writeBoundNode(t, r, node, key, kind, parent)
}

func writeBoundNode(t *testing.T, r pointerFixture, node Node, key, kind, parent string) error {
	t.Helper()
	ctx := t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	tuples := []Tuple{
		pointerTuple(node.Kind, node.ID, TupleOfIssue, KindIssue, key),
		pointerTuple(node.Kind, node.ID, TuplePartOf, kind, parent),
		pointerTuple(node.Kind, node.ID, AttributeText, KindValue, "Retain the saved rows"),
		pointerTuple(node.Kind, node.ID, AttributeRank, KindValue, "a0"),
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

func TestRequirementsKeepCriterionPlacementOnlyUnderAQualifyingExchange(t *testing.T) {
	r := newPointerFixture(t)
	ctx := t.Context()
	makeCriterion := func(answer, issue, project string) Node {
		criterion := pointerNode(blockKind, issue+"/tree#"+uuid.NewString())
		criterion.Supertag, criterion.Project = "criterion", project
		writeInOneTransaction(t, ctx, r.database.Pool, []Node{criterion}, []Tuple{
			pointerTuple(blockKind, criterion.ID, TupleOfIssue, KindIssue, issue),
			pointerTuple(blockKind, criterion.ID, TuplePartOf, KindAsk, answer),
			pointerTuple(blockKind, criterion.ID, AttributeText, KindValue, "Keep the author's original ordering"),
			pointerTuple(blockKind, criterion.ID, AttributeRank, KindValue, "a0"),
		}, "the criterion the person wrote in the exchange")
		return criterion
	}
	criterion := makeCriterion(sourceAsk(t, r, pointerIssue, true), pointerIssue, pointerProject)
	for range 2 {
		id := uuid.NewString()
		if err := writeSourceBoundRequirement(t, r, pointerIssue, id, blockKind, criterion.ID); err != nil {
			t.Fatalf("create a requirement under the person's criterion: %v", err)
		}
		parents, err := CurrentOut(ctx, r.database.Pool, KindRequirement, id, []string{TuplePartOf})
		if err != nil || len(parents) != 1 || parents[0].ToKind != blockKind || parents[0].ToID != criterion.ID {
			t.Fatalf("stored requirement parents = %v (%v), want the same canonical criterion", parents, err)
		}
	}
	t.Run("an agent cannot reparent a criterion by appending tuples alone", func(t *testing.T) {
		before := countTuples(t, ctx, r.database)
		tx, err := r.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		change := pointerTuple(blockKind, criterion.ID, TuplePartOf, KindIssue, pointerIssue)
		change.Who = model.Actor{Kind: KindSession, ID: "source-agent"}
		if err := Write(ctx, tx, nil, []Tuple{change}); !errors.Is(err, ErrConversationState) {
			t.Fatalf("a tuple-only criterion move returned %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if after := countTuples(t, ctx, r.database); after != before {
			t.Fatalf("refused move left %d tuples, want %d", after, before)
		}
	})
	t.Run("a person's comment can support both placements", func(t *testing.T) {
		post := sourceComment(t, r, "", pointerWho)
		if err := writeSourceBoundRequirement(t, r, pointerIssue, uuid.NewString(), KindComment, post); err != nil {
			t.Fatal(err)
		}
		placed := pointerNode(blockKind, pointerIssue+"/tree#"+uuid.NewString())
		placed.Supertag = CriterionSupertag
		if err := writeBoundNode(t, r, placed, pointerIssue, KindComment, post); err != nil {
			t.Fatal(err)
		}
		if err := writeSourceBoundRequirement(t, r, pointerIssue, uuid.NewString(), blockKind, placed.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.database.Pool.Exec(ctx, `update comments set deleted_at=clock_timestamp() where id=$1`, post); err != nil {
			t.Fatal(err)
		}
		var refusal *NeedsSourceError
		id := uuid.NewString()
		if err := writeSourceBoundRequirement(t, r, pointerIssue, id, blockKind, placed.ID); !errors.As(err, &refusal) {
			t.Fatalf("criterion whose source was deleted returned %v", err)
		}
		requireNoNode(t, ctx, r.database, KindRequirement, id)
	})
	if _, err := r.database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ('FAR', 'Other project', 'alice')`); err != nil {
		t.Fatal(err)
	}
	pointerSpec(t, ctx, r.database, "FAR", "FAR-1", 1, "A separate project")
	foreign := makeCriterion(sourceAsk(t, r, "FAR-1", true), "FAR-1", "FAR")
	if _, err := r.database.Pool.Exec(ctx, `update issues set parent_key='FAR-1' where key=$1`, pointerIssue); err != nil {
		t.Fatal(err)
	}
	removedAsk := sourceAsk(t, r, pointerIssue, true)
	removed := makeCriterion(removedAsk, pointerIssue, pointerProject)
	if _, err := r.database.Pool.Exec(ctx, `update asks set answer=null, state='open' where id=$1`, removedAsk); err != nil {
		t.Fatal(err)
	}

	for _, candidate := range []struct {
		name string
		id   string
	}{
		{"a criterion whose source no longer qualifies", removed.ID},
		{"a criterion in a different project even when it is an ancestor", foreign.ID},
		{"a non-criterion block", r.paragraph},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			id := uuid.NewString()
			before := countTuples(t, ctx, r.database)
			var refusal *NeedsSourceError
			if err := writeSourceBoundRequirement(t, r, pointerIssue, id, blockKind, candidate.id); !errors.As(err, &refusal) {
				t.Fatalf("create under %s returned %v, want NeedsSourceError", candidate.name, err)
			}
			requireNoNode(t, ctx, r.database, KindRequirement, id)
			if after := countTuples(t, ctx, r.database); after != before {
				t.Fatalf("refused write left %d tuples, want the original %d", after, before)
			}
		})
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
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	remove := pointerTuple(KindRequirement, id, TuplePartOf, KindAsk, parent)
	remove.Asserted = false
	replace := pointerTuple(KindRequirement, id, TuplePartOf, KindLens, lensTradeOff)
	var refusal *NeedsSourceError
	if err := Write(t.Context(), tx, nil, []Tuple{remove, replace}); !errors.As(err, &refusal) {
		t.Fatalf("direct writer bypass returned %v, want NeedsSourceError", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	placement, err := CurrentOut(t.Context(), r.database.Pool, "requirement", id, []string{TuplePartOf})
	if err != nil || len(placement) != 1 || placement[0].ToID != parent {
		t.Fatalf("refused direct move left placements %v, error %v", placement, err)
	}
}

func TestConversationRowsRequireTheirIssueProjectButTupleOnlyWritesDoNot(t *testing.T) {
	r := newPointerFixture(t)
	ctx := t.Context()
	parent := sourceAsk(t, r, pointerIssue, true)
	placement := SourcePlacement{Issue: pointerIssue, Kind: KindRequirement, ParentKind: KindAsk, ParentID: parent}
	if err := CheckSource(ctx, r.database.Pool, placement); err != nil {
		t.Fatalf("the standalone eligibility read does not take a row project: %v", err)
	}
	node := pointerNode(KindRequirement, uuid.NewString())
	node.State, node.Project = StateProposed, ""
	var denied *NeedsSourceError
	if err := writeBoundNode(t, r, node, pointerIssue, KindAsk, parent); !errors.As(err, &denied) {
		t.Fatalf("a projectless graph row returned %v, want a source refusal", err)
	}
	requireNoNode(t, ctx, r.database, node.Kind, node.ID)
	node.Project = pointerProject
	if err := writeBoundNode(t, r, node, pointerIssue, KindAsk, parent); err != nil {
		t.Fatalf("create with the owning project: %v", err)
	}
	change := pointerTuple(node.Kind, node.ID, AttributeText, KindValue, "Keep the owner project")
	writeInOneTransaction(t, ctx, r.database.Pool, nil, []Tuple{change}, "write a tuple without restating its row project")
	var value string
	if err := r.database.Pool.QueryRow(ctx, `select to_id from graph_tuples
		where from_kind=$1 and from_id=$2 and kind='text' order by seq desc limit 1`, node.Kind, node.ID).Scan(&value); err != nil || value != change.ToID {
		t.Fatalf("the tuple-only write ended with %q: %v", value, err)
	}
}

func TestConversationStateCannotBeBypassedThroughTheCommonWriter(t *testing.T) {
	r := newPointerFixture(t)
	parent := sourceAsk(t, r, pointerIssue, true)
	node := pointerNode(KindRequirement, uuid.NewString())
	node.State = StateSettled
	session := model.Actor{Kind: KindSession, ID: "source-agent"}
	node.MadeBy = session
	err := writeBoundNode(t, r, node, pointerIssue, KindAsk, parent)
	if err == nil {
		t.Fatal("a session created a settled requirement through graphstore.Write")
	}
	requireNoNode(t, t.Context(), r.database, node.Kind, node.ID)
	node.MadeBy = model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}}}
	if err := writeBoundNode(t, r, node, pointerIssue, KindAsk, parent); err != nil {
		t.Fatalf("the approve credential could not create a settled requirement: %v", err)
	}
	edit := pointerTuple(node.Kind, node.ID, AttributeText, KindValue, "change the author's words")
	edit.Who = session
	restated := node
	restated.State, restated.Restates, restated.MadeBy = StateProposed, true, session
	for _, attempt := range []struct {
		name  string
		nodes []Node
	}{
		{name: "bare text tuple"},
		{name: "restating node with a proposed input state", nodes: []Node{restated}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			tx, err := r.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if err := Write(t.Context(), tx, attempt.nodes, []Tuple{edit}); !errors.Is(err, ErrConversationState) {
				t.Fatalf("editing a settled node without reopening returned %v, want ErrConversationState", err)
			}
		})
	}
}

func TestConversationCheckGuardUsesTheCurrentTupleDespiteItsTimestamp(t *testing.T) {
	r := newPointerFixture(t)
	parent := sourceAsk(t, r, pointerIssue, true)
	requirement := uuid.NewString()
	if err := writeSourceBoundRequirement(t, r, pointerIssue, requirement, KindAsk, parent); err != nil {
		t.Fatal(err)
	}
	check := pointerNode(KindCheck, uuid.NewString())
	check.State = StateProposed
	control := pointerTuple(check.Kind, check.ID, "negative_control", KindValue, "insert an extra row")
	ctx := t.Context()
	writeInOneTransaction(t, ctx, r.database.Pool, []Node{check}, []Tuple{
		pointerTuple(check.Kind, check.ID, TupleOfIssue, KindIssue, pointerIssue),
		pointerTuple(check.Kind, check.ID, TuplePartOf, KindAsk, parent),
		pointerTuple(check.Kind, check.ID, TupleServes, KindRequirement, requirement),
		pointerTuple(check.Kind, check.ID, AttributeText, KindValue, "Count the rows"),
		pointerTuple(check.Kind, check.ID, AttributeRank, KindValue, "a1"),
		pointerTuple(check.Kind, check.ID, "when", KindValue, "after_merge"),
		control,
	}, "create an after-merge check with a control")
	when := pointerTuple(check.Kind, check.ID, "when", KindValue, "before_merge")
	when.At = when.At.Add(-time.Second)
	writeInOneTransaction(t, ctx, r.database.Pool, nil, []Tuple{when}, "append the new phase with an earlier timestamp")
	var recorded string
	if err := r.database.Pool.QueryRow(ctx, `select to_id from graph_tuples
		where from_kind='check' and from_id=$1 and kind='when' order by seq desc limit 1`, check.ID).Scan(&recorded); err != nil || recorded != "before_merge" {
		t.Fatalf("current phase = %q (%v), want before_merge", recorded, err)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	control.Asserted = false
	if err := Write(ctx, tx, nil, []Tuple{control}); !errors.Is(err, ErrConversationControl) {
		t.Fatalf("removing the before-merge control returned %v, want ErrConversationControl", err)
	}
}
