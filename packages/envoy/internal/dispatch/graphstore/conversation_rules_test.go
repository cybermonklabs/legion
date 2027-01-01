package graphstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

func (r *conversationRules) checkTuple(id, kind, toKind, toID string, asserted bool) Tuple {
	tuple := r.tuple(id, kind, toKind, toID, asserted, modeltest.BrowserActor("alice"))
	tuple.FromKind = KindCheck
	return tuple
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
	person, a, b := modeltest.BrowserActor("alice"), agentOfPerson("alice", "ses_a1b2c3d4e5f6"), agentOfPerson("alice", "ses_f6e5d4c3b2a1")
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
	id := r.requirement(r.comment(), StateSettled, modeltest.BrowserActor("alice"))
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
	for _, row := range []struct {
		held, written string
		restates      bool
		stored        string
	}{
		{StateProposed, StateProposed, false, StateProposed},
		{StateProposed, StateProposed, true, StateProposed},
		{StateProposed, StateSettled, false, StateSettled},
		{StateProposed, StateSettled, true, StateProposed},
		{StateProposed, StateGone, false, StateGone},
		{StateProposed, StateGone, true, StateGone},
		{StateSettled, StateProposed, false, StateProposed},
		{StateSettled, StateProposed, true, StateSettled},
		{StateSettled, StateSettled, false, StateSettled},
		{StateSettled, StateSettled, true, StateSettled},
		{StateSettled, StateGone, false, StateGone},
		{StateSettled, StateGone, true, StateGone},
		{StateGone, StateProposed, false, StateProposed},
		{StateGone, StateProposed, true, StateProposed},
		{StateGone, StateSettled, false, StateSettled},
		{StateGone, StateSettled, true, StateSettled},
		{StateGone, StateGone, false, StateGone},
		{StateGone, StateGone, true, StateGone},
	} {
		node := Node{
			Kind: authorOnlyTestKind, ID: fmt.Sprintf("STATE-%s-%s-%t", row.held, row.written, row.restates), Supertag: authorOnlyTestKind,
			Visibility: VisibilityProject, State: row.held, Project: "CORE", MadeAt: at, MadeBy: model.Actor{Kind: "user", ID: "alice"},
			SourceEvent: NoEvent,
		}
		writeNode(t, ctx, database, node)
		node.State, node.Restates, node.MadeAt = row.written, row.restates, at.Add(time.Minute)
		writeNode(t, ctx, database, node)
		var stored string
		if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, node.Kind, node.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != row.stored {
			t.Errorf("a write naming %s with restates %t over %s stores %s, want %s", row.written, row.restates, row.held, stored, row.stored)
		}
		if judged := storedState(row.held, row.written, row.restates); judged != row.stored {
			t.Errorf("the guard judges a write naming %s with restates %t over %s as %s, want %s", row.written, row.restates, row.held, judged, row.stored)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestOnePersonAtTheBrowserIsOneWriterAndNoAgentOrTokenIsThem(t *testing.T) {
	t.Parallel()
	browser := model.Actor{Kind: "user", ID: "alice", Proven: true}
	byToken := model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{TokenID: "tok_0123456789", Scopes: []string{model.ScopePerson}}}
	commandBar := func(run string) model.Actor {
		return model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}}
	}
	byCommandBar := commandBar("run-0123")
	byAgent := agentOfPerson("alice", "ses_a1b2c3d4e5f6").Recorded()
	unrecorded := model.Actor{Kind: "session", ID: "ses_named0123456"}
	for _, row := range []struct {
		name            string
		written, writer model.Actor
		same            bool
	}{
		{"a person at the browser on both acts", browser, browser, true},
		{"a token of that person after the person at the browser", browser, byToken, false},
		{"an agent of that person after the person at the browser", browser, byAgent, false},
		{"the person at the browser after the agent", byAgent, browser, false},
		{"the command bar for that person after the person at the browser", browser, byCommandBar, false},
		{"the person at the browser after the command bar", byCommandBar, browser, false},
		{"two runs of the command bar for that person", byCommandBar, commandBar("run-4567"), false},
		{"one run of the command bar on both acts", byCommandBar, byCommandBar, false},
		{"a recorded act that names nothing, after the person at the browser", model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{}}, browser, true},
		{"two acts of one agent session whose session no credential proved", unrecorded, unrecorded, false},
		{"another person at the browser", browser, model.Actor{Kind: "user", ID: "bob", Proven: true}, false},
	} {
		if got := sameWriter(row.written, row.writer); got != row.same {
			t.Errorf("%s: sameWriter answers %t, want %t", row.name, got, row.same)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonWithoutApproveDeletesTheProposalTheyWroteAtTheBrowser(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	writes := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}
	}
	proposal := r.requirement(r.comment(), StateProposed, writes("alice"))
	var permission *ConversationPermissionError
	if err := r.moved(proposal, StateGone, writes("bob")); !errors.As(err, &permission) {
		t.Fatalf("another person without approve deletes alice's proposal: %v, want a ConversationPermissionError", err)
	}
	if err := r.moved(proposal, StateGone, writes("alice")); err != nil {
		t.Fatalf("alice, without approve, deletes the proposal she wrote: %v", err)
	}
	if err := r.moved(proposal, StateProposed, writes("alice")); err != nil {
		t.Fatalf("alice restores the proposal she deleted: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARequirementStandsUnderOneNodeAndNamesOneIssue(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := modeltest.BrowserActor("alice")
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
	person := modeltest.BrowserActor("alice")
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
	alice := modeltest.BrowserActor("alice")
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

// If this test fails because it is brittle, delete it.
func TestAPostAnAgentWroteForAPersonIsNoSourceOfARequirement(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := modeltest.BrowserActor("alice")
	const (
		person = `{"kind":"user","id":"alice"}`
		agent  = `{"kind":"user","id":"alice","proven":true,"act":{"session":"ses_a1b2c3d4e5f6","session_proven":true,"scopes":["person"]}}`
		alone  = `{"kind":"session","id":"ses_f6e5d4c3b2a1"}`
	)
	seed := func(statement string, args ...any) string {
		t.Helper()
		var id string
		if err := r.database.Pool.QueryRow(r.ctx, statement, args...).Scan(&id); err != nil {
			t.Fatalf("seed a post: %v", err)
		}
		return id
	}
	comment := func(author string, replyTo, answers any) string {
		return seed(`insert into comments (issue_key, author, body, reply_to, answers)
			values ($1, $2::jsonb, 'Keep the order.', $3::uuid, $4::uuid) returning id::text`, r.issue(1), author, replyTo, answers)
	}
	message := func(author string, inReplyTo any) string {
		return seed(`insert into messages (issue_key, author, body, in_reply_to)
			values ($1, $2::jsonb, 'Keep the order.', $3::uuid) returning id::text`, r.issue(1), author, inReplyTo)
	}
	for _, source := range []struct {
		name, kind string
		post       func(author string) string
	}{
		{"a comment", KindComment, func(author string) string { return comment(author, nil, nil) }},
		{"an agent's comment replied to", KindComment, func(author string) string {
			root := comment(alone, nil, nil)
			comment(author, root, nil)
			return root
		}},
		{"an agent's comment answered", KindComment, func(author string) string {
			head := comment(alone, nil, nil)
			answered := comment(alone, head, head)
			comment(author, head, answered)
			return answered
		}},
		{"a message", KindMessage, func(author string) string { return message(author, nil) }},
		{"an agent's message replied to", KindMessage, func(author string) string {
			root := message(alone, nil)
			message(author, root)
			return root
		}},
	} {
		for _, writer := range []struct {
			name, author string
			taken        bool
		}{{"alice at the browser", person, true}, {"an agent of alice", agent, false}} {
			id, under := uuid.NewString(), source.post(writer.author)
			err := r.write([]Node{r.node(id, StateSettled, alice)}, []Tuple{
				r.tuple(id, TupleOfIssue, KindIssue, r.issue(1), true, alice),
				r.tuple(id, TuplePartOf, source.kind, under, true, alice),
				r.tuple(id, AttributeText, KindValue, "Writes keep their order.", true, alice),
			})
			var link *ConversationLinkError
			switch {
			case writer.taken && err != nil:
				t.Errorf("a requirement under %s, written by %s: %v", source.name, writer.name, err)
			case !writer.taken && (!errors.As(err, &link) || link.ToID != under):
				t.Errorf("a requirement under %s, written by %s: %v, want a ConversationLinkError naming %s", source.name, writer.name, err, under)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheStatementArmsRefuseRequirementsAndChecks(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := modeltest.BrowserActor("alice")
	id := uuid.NewString()
	for _, write := range []struct {
		name   string
		nodes  []Node
		tuples []Tuple
		claims []Claim
	}{
		{"a requirement", []Node{r.node(id, StateSettled, alice)}, nil, nil},
		{"a requirement's tuple", nil, []Tuple{r.tuple(id, AttributeText, KindValue, "A rule.", true, alice)}, nil},
		{"a check's claim", nil, nil, []Claim{{FromKind: KindCheck, FromID: id, Kind: TupleServes, ToKind: KindRequirement, ToID: id, At: r.at, Who: alice}}},
	} {
		_, _, armsErr := WriteArms(1, write.nodes, write.tuples, write.claims)
		_, _, _, uncausedErr := WriteArmsUncaused(1, write.nodes, write.tuples, write.claims)
		for _, err := range []error{armsErr, uncausedErr} {
			if err == nil || !strings.Contains(err.Error(), "never by the arms of a caller's statement") {
				t.Errorf("%s in a caller's statement arms: %v, want the refusal that sends it to Write", write.name, err)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryWriteLeavesEachCheckServingARequirement(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := modeltest.BrowserActor("alice")
	first, second := r.requirement(r.comment(), StateSettled, alice), r.requirement(r.comment(), StateSettled, alice)
	check := func(id string, tuples ...Tuple) error {
		node := r.node(id, StateSettled, alice)
		node.Kind, node.Supertag = KindCheck, KindCheck
		return r.write([]Node{node}, append([]Tuple{r.checkTuple(id, TupleOfIssue, KindIssue, r.issue(1), true)}, tuples...))
	}
	under, serves := func(id, requirement string) Tuple {
		return r.checkTuple(id, TuplePartOf, KindRequirement, requirement, true)
	}, func(id, requirement string, asserted bool) Tuple {
		return r.checkTuple(id, TupleServes, KindRequirement, requirement, asserted)
	}
	text := func(id string) Tuple { return r.checkTuple(id, AttributeText, KindValue, "It runs.", true) }

	stray := uuid.NewString()
	var unserved *CheckUnservedError
	if err := check(stray, under(stray, first), serves(stray, second, true), text(stray)); !errors.As(err, &unserved) || unserved.Requirement != first {
		t.Errorf("a check under a requirement it does not serve: %v, want a CheckUnservedError naming %s", err, first)
	}
	placed := uuid.NewString()
	if err := check(placed, under(placed, first), serves(placed, first, true), text(placed)); err != nil {
		t.Fatalf("a check under the requirement it serves: %v", err)
	}
	if err := r.write(nil, []Tuple{serves(placed, second, true), serves(placed, first, false)}); !errors.As(err, &unserved) || unserved.ID != placed {
		t.Errorf("a write that ends the serves of the requirement the check stands under: %v, want a CheckUnservedError naming %s", err, placed)
	}

	lone := uuid.NewString()
	if err := check(lone, r.checkTuple(lone, TuplePartOf, KindComment, r.comment(), true), serves(lone, second, true), text(lone)); err != nil {
		t.Fatalf("a check under a comment that serves the second requirement: %v", err)
	}
	var stranded *ChecksServingNothingError
	if err := r.write(nil, []Tuple{serves(lone, second, false)}); !errors.As(err, &stranded) || !slices.Equal(stranded.Checks, []string{lone}) {
		t.Errorf("a write that ends the check's last serves: %v, want a ChecksServingNothingError naming %s", err, lone)
	}
	if err := r.moved(second, StateGone, alice); !errors.As(err, &stranded) || !slices.Equal(stranded.Checks, []string{lone}) {
		t.Errorf("a delete of the only requirement the check serves: %v, want a ChecksServingNothingError naming %s", err, lone)
	}

	batch := func(keys ...[2]string) error {
		tx, err := r.database.Pool.Begin(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(r.ctx)
		if err := WriteEach(r.ctx, tx, func(write WriteFunc) error {
			for _, key := range keys {
				node, _, err := ReadAnyNode(r.ctx, tx, key[0], key[1])
				if err != nil {
					return err
				}
				r.at = r.at.Add(time.Minute)
				node.State, node.Restates, node.KeepsCause, node.Changed, node.MadeBy, node.MadeAt = StateGone, false, true, true, alice, r.at
				if err := write([]Node{node}, nil); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		return tx.Commit(r.ctx)
	}
	if err := batch([2]string{KindRequirement, second}); !errors.As(err, &stranded) {
		t.Errorf("one batch that deletes the requirement alone: %v, want a ChecksServingNothingError", err)
	}
	if err := batch([2]string{KindRequirement, second}, [2]string{KindCheck, lone}); err != nil {
		t.Fatalf("one batch that deletes the requirement and then the check that serves it alone: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARequirementIsInItsIssuesProject(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice := modeltest.BrowserActor("alice")
	id := uuid.NewString()
	node := r.node(id, StateSettled, alice)
	node.Project = ""
	var shape *ConversationShapeError
	if err := r.write([]Node{node}, []Tuple{
		r.tuple(id, TupleOfIssue, KindIssue, r.issue(1), true, alice),
		r.tuple(id, TuplePartOf, KindComment, r.comment(), true, alice),
		r.tuple(id, AttributeText, KindValue, "Writes keep their order.", true, alice),
	}); !errors.As(err, &shape) || shape.IssueProject != conversationRulesProject {
		t.Fatalf("a requirement in no project, of an issue of %s: %v, want a ConversationShapeError", conversationRulesProject, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAWriterStatesNoStateOfARequirementByATuple(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	agent := agentOfPerson("alice", "ses_a1b2c3d4e5f6")
	id := r.requirement(r.comment(), StateProposed, agent)
	err := r.write(nil, []Tuple{r.tuple(id, AttributeState, KindValue, StateSettled, true, agent)})
	if err == nil || !strings.Contains(err.Error(), "takes no state tuple from its writer") {
		t.Fatalf("an agent's state tuple naming its proposal settled: %v, want a refusal", err)
	}
	held, _, err := ReadConversationNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil || held.State != StateProposed || held.WasSettled {
		t.Fatalf("the proposal is %s, settled once %t (%v), want proposed and never settled", held.State, held.WasSettled, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnlyAnApproverRestatesASettledRequirementAsItsSettler(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	alice, bob, agent := modeltest.BrowserActor("alice"), modeltest.BrowserActor("bob"), agentOfPerson("alice", "ses_a1b2c3d4e5f6")
	id := r.requirement(r.comment(), StateSettled, alice)
	restate := func(node, tuple model.Actor) error {
		return r.moved(id, StateSettled, node, r.tuple(id, AttributeState, KindValue, StateSettled, true, tuple))
	}
	for _, row := range []struct {
		name        string
		node, tuple model.Actor
	}{
		{"an agent without approve restates the settled requirement", agent, agent},
		{"bob writes the node and states alice as its settler", bob, alice},
	} {
		if err := restate(row.node, row.tuple); err == nil || !strings.Contains(err.Error(), "takes no state tuple from its writer") {
			t.Fatalf("%s: %v, want a refusal", row.name, err)
		}
	}
	if err := r.write(nil, []Tuple{r.tuple(id, AttributeState, KindValue, StateProposed, true, bob)}); err == nil {
		t.Fatal("bob's state tuple naming the settled requirement proposed, with no node, is written")
	}
	if err := restate(bob, bob); err != nil {
		t.Fatalf("bob, who holds approve, restates the settled requirement: %v", err)
	}
	held, _, err := ReadConversationNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil || held.State != StateSettled || held.StatedBy.ID != "bob" {
		t.Fatalf("the requirement is %s, stated by %q (%v), want settled by bob", held.State, held.StatedBy.ID, err)
	}
	storetest.LeaveWritersToEvents(t, r.database, AttributeState)
	held, _, err = ReadConversationNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil || held.State != StateSettled || held.StatedBy.ID != "bob" {
		t.Fatalf("with its writers in their events alone the requirement is %s, stated by %q (%v), want settled by bob", held.State, held.StatedBy.ID, err)
	}
	if tag, err := r.database.Pool.Exec(r.ctx, `delete from graph_tuples where from_id = $1 and kind = $2`, id, AttributeState); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("take the requirement's state rows away: %d rows, %v", tag.RowsAffected(), err)
	}
	held, _, err = ReadConversationNode(r.ctx, r.database.Pool, KindRequirement, id)
	if err != nil || held.StatedBy.ID != "" || held.WasSettled {
		t.Fatalf("without its state rows the requirement is stated by %q, settled once %t (%v), want no writer and never settled: only a document's block may lack its first state",
			held.StatedBy.ID, held.WasSettled, err)
	}
}

func TestAReadAsksForTheWriterOnlyOfATupleThatItsReaderSees(t *testing.T) {
	t.Parallel()
	r := newConversationRules(t)
	id := r.requirement(r.comment(), StateSettled, modeltest.BrowserActor("alice"))
	storetest.LeaveWritersToEvents(t, r.database, AttributeState, TupleOfIssue)
	storetest.HideRowsWithoutWriters(t, r.database)
	carol := store.WithViewer(r.ctx, store.Viewer{Person: "carol", Sees: []string{conversationRulesProject}})
	request := storetest.Request(t, r.database).Pool
	for name, read := range map[string]func(ctx context.Context, q store.Queryer) (int, error){
		"CurrentOut": func(ctx context.Context, q store.Queryer) (int, error) {
			tuples, err := CurrentOut(ctx, q, KindRequirement, id, []string{TupleOfIssue})
			return len(tuples), err
		},
		"CurrentIn": func(ctx context.Context, q store.Queryer) (int, error) {
			tuples, err := CurrentIn(ctx, q, KindIssue, r.issue(1), []string{TupleOfIssue})
			return len(tuples), err
		},
		"History": func(ctx context.Context, q store.Queryer) (int, error) {
			tuples, err := History(ctx, q, KindRequirement, id, AttributeState)
			return len(tuples), err
		},
		"NewestWritersSQL": func(ctx context.Context, q store.Queryer) (int, error) {
			rows, err := q.Query(ctx, NewestWritersSQL, KindRequirement, id, []string{AttributeState})
			if err != nil {
				return 0, err
			}
			defer rows.Close()
			found := 0
			for rows.Next() {
				found++
			}
			return found, rows.Err()
		},
		"ReadConversationNode": func(ctx context.Context, q store.Queryer) (int, error) {
			held, _, err := ReadConversationNode(ctx, q, KindRequirement, id)
			return len(held.StatedBy.ID), err
		},
	} {
		if _, err := read(r.ctx, r.database.Pool); err == nil || !strings.Contains(err.Error(), storetest.HiddenWriterAsked) {
			t.Errorf("%s for the server, which sees the tuple: %v, want it to ask for the writer", name, err)
		}
		if found, err := read(carol, request); err != nil || found != 0 {
			t.Errorf("%s for a reader who does not see the tuple answers %d (%v), want nothing and no question for its writer", name, found, err)
		}
	}
}
