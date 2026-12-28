package graphstore

import (
	"context"
	"errors"
	"fmt"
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

func (r *conversationRules) requirement(source string, who model.Actor) string {
	r.t.Helper()
	id := uuid.NewString()
	if err := r.write([]Node{r.node(id, StateSettled, who)}, []Tuple{
		r.tuple(id, TupleOfIssue, KindIssue, r.issue(1), true, who),
		r.tuple(id, TuplePartOf, KindComment, source, true, who),
		r.tuple(id, AttributeText, KindValue, "Writes keep their order.", true, who),
	}); err != nil {
		r.t.Fatalf("write a requirement: %v", err)
	}
	return id
}

// If this test fails because it is brittle, delete it.
func TestTheGuardJudgesTheStateTheStoreKeeps(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	id := r.requirement(r.comment(), model.BrowserActor("alice"))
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

	id := r.requirement(source, alice)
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
	gone, _, err := ReadAnyNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil {
		t.Fatal(err)
	}
	gone.State, gone.Restates, gone.KeepsCause, gone.Changed, gone.MadeAt, gone.MadeBy = StateGone, false, true, true, r.at.Add(time.Minute), alice
	if err := r.write([]Node{gone}, nil); err != nil {
		t.Fatalf("delete the requirement: %v", err)
	}
	refused("a gone requirement given a second of_issue", r.write(nil,
		[]Tuple{r.tuple(id, TupleOfIssue, KindIssue, r.issue(2), true, alice)}))
}
