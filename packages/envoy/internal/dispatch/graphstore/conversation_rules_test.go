package graphstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const conversationRulesProject = "RULE"

type conversationRules struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	at       time.Time
}

func newConversationRules(t *testing.T) *conversationRules {
	t.Helper()
	r := &conversationRules{t: t, ctx: context.Background(), database: storetest.Open(t), at: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	if _, err := r.database.Pool.Exec(r.ctx, `
		insert into projects (key, name, default_assignee) values ($1, 'Rules', 'alice');
	`, conversationRulesProject); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := r.database.Pool.Exec(r.ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-1', $1, 1, 'The rules', '{"kind":"user","id":"alice"}', 'n'),
		       ($1 || '-2', $1, 2, 'Another issue', '{"kind":"user","id":"alice"}', 'o')
	`, conversationRulesProject); err != nil {
		t.Fatalf("create the issues: %v", err)
	}
	return r
}

func (r *conversationRules) issue(number int) string {
	return fmt.Sprintf("%s-%d", conversationRulesProject, number)
}

func (r *conversationRules) comment() string {
	r.t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(r.ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text
	`, r.issue(1)).Scan(&id); err != nil {
		r.t.Fatalf("create the comment: %v", err)
	}
	return id
}

func (r *conversationRules) write(nodes []Node, tuples []Tuple) error {
	r.t.Helper()
	tx, err := r.database.Pool.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if err := Write(r.ctx, tx, nodes, tuples); err != nil {
		return err
	}
	return tx.Commit(r.ctx)
}

func (r *conversationRules) node(id, state string, who model.Actor) Node {
	return Node{
		Kind: KindRequirement, ID: id, Supertag: KindRequirement, Visibility: VisibilityProject, State: state,
		Project: conversationRulesProject, Attributes: NoAttributes{}, MadeAt: r.at, MadeBy: who, SourceEvent: NoEvent, Changed: true,
	}
}

func (r *conversationRules) tuple(id, kind, toKind, toID string, asserted bool, who model.Actor) Tuple {
	return Tuple{FromKind: KindRequirement, FromID: id, Kind: kind, ToKind: toKind, ToID: toID, At: r.at, Who: who, SourceEvent: NoEvent, Asserted: asserted}
}

func (r *conversationRules) requirement(source, state string, who model.Actor) string {
	r.t.Helper()
	id := uuid.NewString()
	if err := r.write([]Node{r.node(id, state, who)}, []Tuple{
		r.tuple(id, TupleOfIssue, KindIssue, r.issue(1), true, who),
		r.tuple(id, TuplePartOf, KindComment, source, true, who),
		r.tuple(id, AttributeText, KindValue, "Writes keep their order.", true, who),
	}); err != nil {
		r.t.Fatalf("write a requirement: %v", err)
	}
	return id
}

func (r *conversationRules) moved(id, state string, who model.Actor, tuples ...Tuple) error {
	r.t.Helper()
	node, _, err := ReadAnyNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil {
		r.t.Fatal(err)
	}
	r.at = r.at.Add(time.Minute)
	node.State, node.Restates, node.KeepsCause, node.Changed, node.MadeBy, node.MadeAt = state, false, true, true, who, r.at
	return r.write([]Node{node}, tuples)
}

func agentOfPerson(person, session string) model.Actor {
	return model.Actor{
		Kind: "user", ID: person, Proven: true,
		Act:        &model.ActorAct{Session: session, SessionProven: true, Scopes: []string{model.ScopePerson}},
		Credential: &model.Credential{Session: session, Scopes: []string{model.ScopePerson}},
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAgentDeletesOnlyAProposalItWroteThatWasNeverSettled(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	person, a, b := model.BrowserActor("alice"), agentOfPerson("alice", "ses_a1b2c3d4e5f6"), agentOfPerson("alice", "ses_f6e5d4c3b2a1")
	refused := func(name string, err error) {
		t.Helper()
		var permission *ConversationPermissionError
		if !errors.As(err, &permission) {
			t.Errorf("%s: %v, want a ConversationPermissionError", name, err)
		}
	}
	taken := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	edit := func(id string, who model.Actor) Tuple {
		return r.tuple(id, AttributeText, KindValue, "Reworded by "+who.ID+".", true, who)
	}

	accepted := r.requirement(r.comment(), StateSettled, person)
	taken("an agent of alice edits her settled requirement", r.moved(accepted, StateProposed, a, edit(accepted, a)))
	refused("that agent deletes the requirement it made proposed", r.moved(accepted, StateGone, a))

	reaccepted := r.requirement(r.comment(), StateProposed, a)
	taken("alice accepts the agent's proposal", r.moved(reaccepted, StateSettled, person))
	taken("the agent edits it", r.moved(reaccepted, StateProposed, a, edit(reaccepted, a)))
	refused("the agent deletes its proposal, which was settled once", r.moved(reaccepted, StateGone, a))

	proposal := r.requirement(r.comment(), StateProposed, a)
	refused("another agent of alice deletes it", r.moved(proposal, StateGone, b))
	taken("the agent that wrote it deletes it", r.moved(proposal, StateGone, a))
	refused("another agent of alice restores it", r.moved(proposal, StateProposed, b))
	taken("the agent that deleted it restores it", r.moved(proposal, StateProposed, a))

	for _, id := range []string{accepted, reaccepted, proposal} {
		taken("alice deletes "+id, r.moved(id, StateGone, person))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheGuardJudgesTheStateTheStoreKeeps(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	id := r.requirement(r.comment(), StateSettled, model.BrowserActor("alice"))
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef", Credential: &model.Credential{Scopes: []string{}}}
	node, _, err := ReadAnyNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil {
		t.Fatal(err)
	}
	node.State, node.Restates, node.KeepsCause, node.Changed, node.MadeBy, node.MadeAt = StateProposed, true, true, true, agent, r.at.Add(time.Minute)
	edit := []Tuple{r.tuple(id, AttributeText, KindValue, "An agent's words.", true, agent)}
	var permission *ConversationPermissionError
	if err := r.write([]Node{node}, edit); !errors.As(err, &permission) {
		t.Fatalf("a restating write naming proposed, by a writer without approve, changes the text of a settled requirement the store keeps settled: %v", err)
	}
	node.Restates = false
	if err := r.write([]Node{node}, edit); err != nil {
		t.Fatalf("a writer without approve edits a settled requirement and makes it proposed: %v", err)
	}
	if held, _, err := ReadAnyNode(r.ctx, r.database.Pool, KindRequirement, id); err != nil || held.State != StateProposed {
		t.Fatalf("the edited requirement is %s (%v), want proposed", held.State, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheGuardsStateIsTheStateAWriteStores(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedSupertags(t, ctx, database, authorOnlyTestKind)
	at := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	states := []string{StateProposed, StateSettled, StateGone}
	for _, held := range states {
		for _, written := range states {
			for _, restates := range []bool{false, true} {
				node := Node{
					Kind: authorOnlyTestKind, ID: fmt.Sprintf("STATE-%s-%s-%t", held, written, restates), Supertag: authorOnlyTestKind,
					Visibility: VisibilityProject, State: held, Project: "CORE", MadeAt: at, MadeBy: model.Actor{Kind: "user", ID: "alice"},
					SourceEvent: NoEvent,
				}
				writeNode(t, ctx, database, node)
				node.State, node.Restates, node.MadeAt = written, restates, at.Add(time.Minute)
				writeNode(t, ctx, database, node)
				var stored string
				if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, node.Kind, node.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if want := storedState(held, written, restates); stored != want {
					t.Errorf("a write naming %s with restates %t over %s stores %s, and storedState answers %s", written, restates, held, stored, want)
				}
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARequirementStandsUnderOneNodeAndNamesOneIssue(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := model.BrowserActor("alice")
	source := r.comment()
	refused := func(name string, err error) {
		t.Helper()
		var shape *ConversationShapeError
		if !errors.As(err, &shape) {
			t.Errorf("%s: %v, want a ConversationShapeError", name, err)
		}
	}
	text := func(id string) Tuple { return r.tuple(id, AttributeText, KindValue, "A rule.", true, alice) }
	bare := uuid.NewString()
	refused("a requirement written under no node", r.write([]Node{r.node(bare, StateProposed, alice)},
		[]Tuple{r.tuple(bare, TupleOfIssue, KindIssue, r.issue(1), true, alice), text(bare)}))
	refused("a requirement written under no node and naming no issue", r.write([]Node{r.node(bare, StateProposed, alice)},
		[]Tuple{text(bare)}))

	id := r.requirement(source, StateSettled, alice)
	refused("a write that retracts the requirement's part_of alone", r.write(nil,
		[]Tuple{r.tuple(id, TuplePartOf, KindComment, source, false, alice)}))
	refused("a second of_issue to another issue", r.write(nil,
		[]Tuple{r.tuple(id, TupleOfIssue, KindIssue, r.issue(2), true, alice)}))
	moved := r.comment()
	if err := r.write(nil, []Tuple{
		r.tuple(id, TuplePartOf, KindComment, source, false, alice), r.tuple(id, TuplePartOf, KindComment, moved, true, alice),
	}); err != nil {
		t.Fatalf("a move of the requirement to another source: %v", err)
	}
	placed, err := CurrentOut(r.ctx, r.database.Pool, KindRequirement, id, []string{TuplePartOf})
	if err != nil || len(placed) != 1 || placed[0].ToID != moved {
		t.Fatalf("the moved requirement stands under %+v (%v), want the comment %s alone", placed, err, moved)
	}
	if err := r.moved(id, StateGone, alice); err != nil {
		t.Fatalf("delete the requirement: %v", err)
	}
	refused("a gone requirement given a second of_issue", r.write(nil,
		[]Tuple{r.tuple(id, TupleOfIssue, KindIssue, r.issue(2), true, alice)}))
}

// If this test fails because it is brittle, delete it.
func TestARestoreStandsOnlyUnderASourceThatIsThereNow(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	person := model.BrowserActor("alice")
	source := r.comment()
	id := r.requirement(source, StateSettled, person)
	if err := r.moved(id, StateGone, person); err != nil {
		t.Fatalf("delete the requirement: %v", err)
	}
	if _, err := r.database.Pool.Exec(r.ctx, `update comments set deleted_at = now() where id = $1::uuid`, source); err != nil {
		t.Fatalf("delete its comment: %v", err)
	}
	var link *ConversationLinkError
	if err := r.moved(id, StateSettled, person); !errors.As(err, &link) || link.ToID != source {
		t.Fatalf("a restore under the comment deleted while the requirement was gone: %v, want a ConversationLinkError naming the comment", err)
	}
	there := r.comment()
	if err := r.moved(id, StateSettled, person,
		r.tuple(id, TuplePartOf, KindComment, source, false, person), r.tuple(id, TuplePartOf, KindComment, there, true, person)); err != nil {
		t.Fatalf("a restore that moves the requirement under a comment that is there: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheUncausedWritePathRefusesRequirementsAndChecks(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := model.BrowserActor("alice")
	id := uuid.NewString()
	nodes, tuples := []Node{r.node(id, StateProposed, alice)}, []Tuple{r.tuple(id, TupleOfIssue, KindIssue, r.issue(1), true, alice)}
	for _, write := range []struct {
		name  string
		queue func(*store.WriteBatch)
	}{
		{"QueueNodes of a requirement", func(b *store.WriteBatch) { QueueNodes(b, PlanUncaused(nodes, nil)) }},
		{"QueueCaused of a requirement's tuple", func(b *store.WriteBatch) { QueueCaused(b, PlanUncaused(nil, tuples), NoEvent) }},
	} {
		tx, err := r.database.Pool.Begin(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = store.RunWrite(r.ctx, tx, func(b *store.WriteBatch) error {
			write.queue(b)
			return nil
		})
		_ = tx.Rollback(r.ctx)
		if err == nil || !strings.Contains(err.Error(), "never by an uncaused write") {
			t.Errorf("%s: %v, want the refusal that sends it to Write", write.name, err)
		}
	}
}
