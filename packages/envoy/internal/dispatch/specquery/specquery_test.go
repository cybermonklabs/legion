package specquery_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	specProject   = "SPEC"
	headStatement = "from spec_query_heads where issue_key = any($1) order by issue_key for no key update"
	emptyDigest   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

var (
	person = model.BrowserActor("alice")
	agent  = model.Actor{
		Kind: "user", ID: "alice", Proven: true,
		Act:        &model.ActorAct{Session: "ses_a1b2c3d4e5f6", SessionProven: true, Scopes: []string{model.ScopePerson}},
		Credential: &model.Credential{Session: "ses_a1b2c3d4e5f6", Scopes: []string{model.ScopePerson}},
	}
)

type fixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	at       time.Time
	source   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), database: storetest.Open(t), at: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)}
	if _, err := f.database.Pool.Exec(f.ctx, `insert into projects (key, name, default_assignee) values ($1, 'Spec', 'alice')`, specProject); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-1', $1, 1, 'The spec', '{"kind":"user","id":"alice"}', 'n'),
		       ($1 || '-2', $1, 2, 'Another issue', '{"kind":"user","id":"alice"}', 'o')
	`, specProject); err != nil {
		t.Fatalf("create the issues: %v", err)
	}
	if err := f.database.Pool.QueryRow(f.ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text
	`, f.issue(1)).Scan(&f.source); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	return f
}

func (f *fixture) issue(number int) string { return fmt.Sprintf("%s-%d", specProject, number) }

func (f *fixture) tick() time.Time {
	f.at = f.at.Add(time.Minute)
	return f.at
}

func (f *fixture) node(kind, id, state string, who model.Actor) graphstore.Node {
	return graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: state, Project: specProject,
		Attributes: graphstore.NoAttributes{}, MadeAt: f.tick(), MadeBy: who, SourceEvent: graphstore.NoEvent, Changed: true,
	}
}

func (f *fixture) tuple(fromKind, fromID, kind, toKind, toID string, who model.Actor) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: fromKind, FromID: fromID, Kind: kind, ToKind: toKind, ToID: toID,
		At: f.at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
}

func (f *fixture) requirementWrite(id, state string, who model.Actor) ([]graphstore.Node, []graphstore.Tuple) {
	node := f.node(graphstore.KindRequirement, id, state, who)
	return []graphstore.Node{node}, []graphstore.Tuple{
		f.tuple(graphstore.KindRequirement, id, graphstore.TupleOfIssue, graphstore.KindIssue, f.issue(1), who),
		f.tuple(graphstore.KindRequirement, id, graphstore.TuplePartOf, graphstore.KindComment, f.source, who),
		f.tuple(graphstore.KindRequirement, id, graphstore.AttributeText, graphstore.KindValue, "Writes keep their order.", who),
	}
}

func (f *fixture) commit(write func(tx pgx.Tx) error) error {
	f.t.Helper()
	return pgx.BeginFunc(f.ctx, f.database.Pool, write)
}

func (f *fixture) write(nodes []graphstore.Node, tuples []graphstore.Tuple) error {
	f.t.Helper()
	return f.commit(func(tx pgx.Tx) error { return graphstore.Write(f.ctx, tx, nodes, tuples) })
}

func (f *fixture) requirement(state string, who model.Actor) string {
	f.t.Helper()
	id := uuid.NewString()
	if err := f.write(f.requirementWrite(id, state, who)); err != nil {
		f.t.Fatalf("write a %s requirement: %v", state, err)
	}
	return id
}

func (f *fixture) check(requirement, state string, who model.Actor) string {
	f.t.Helper()
	id := uuid.NewString()
	node := f.node(graphstore.KindCheck, id, state, who)
	if err := f.write([]graphstore.Node{node}, []graphstore.Tuple{
		f.tuple(graphstore.KindCheck, id, graphstore.TupleOfIssue, graphstore.KindIssue, f.issue(1), who),
		f.tuple(graphstore.KindCheck, id, graphstore.TuplePartOf, graphstore.KindRequirement, requirement, who),
		f.tuple(graphstore.KindCheck, id, graphstore.TupleServes, graphstore.KindRequirement, requirement, who),
		f.tuple(graphstore.KindCheck, id, "surface", graphstore.KindValue, "cli", who),
		f.tuple(graphstore.KindCheck, id, graphstore.AttributeText, graphstore.KindValue, "It keeps the order.", who),
	}); err != nil {
		f.t.Fatalf("write a %s check: %v", state, err)
	}
	return id
}

func (f *fixture) held(kind, id, state string, who model.Actor) graphstore.Node {
	f.t.Helper()
	node, found, err := graphstore.ReadAnyNode(f.ctx, f.database.Pool, kind, id)
	if err != nil || !found {
		f.t.Fatalf("read the %s %s: found %t, %v", kind, id, found, err)
	}
	node.State, node.Restates, node.KeepsCause, node.Changed, node.MadeBy, node.MadeAt = state, false, true, true, who, f.tick()
	return node
}

func (f *fixture) moved(kind, id, state string, who model.Actor, tuples ...graphstore.Tuple) error {
	f.t.Helper()
	return f.write([]graphstore.Node{f.held(kind, id, state, who)}, tuples)
}

func (f *fixture) writeState(state, requirement, check string) error {
	f.t.Helper()
	roots := []graphstore.Node{
		f.held(graphstore.KindRequirement, requirement, state, person),
		f.held(graphstore.KindCheck, check, state, person),
	}
	return f.commit(func(tx pgx.Tx) error {
		_, err := graphstore.WriteState(f.ctx, tx, roots, state, f.tick(), person)
		return err
	})
}

func (f *fixture) head(issue string) specquery.Head {
	f.t.Helper()
	head, found, err := specquery.ReadHead(f.ctx, f.database.Pool, issue)
	if err != nil || !found {
		f.t.Fatalf("read the spec query head of %s: found %t, %v", issue, found, err)
	}
	return head
}

func (f *fixture) query(issue string) specquery.Query {
	f.t.Helper()
	query, err := specquery.Read(f.ctx, f.database.Pool, issue)
	if err != nil {
		f.t.Fatalf("read the spec query of %s: %v", issue, err)
	}
	return query
}

func (f *fixture) answer(issue string) string {
	f.t.Helper()
	return specquery.Digest(specquery.Record(f.query(issue)))
}

type race struct {
	waits  string
	head   specquery.Head
	answer string
	query  specquery.Query
}

func (f *fixture) race() race {
	f.t.Helper()
	f.requirement(graphstore.StateSettled, person)
	first, err := f.database.Pool.Begin(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer first.Rollback(f.ctx)
	firstNodes, firstTuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
	if err := graphstore.Write(f.ctx, first, firstNodes, firstTuples); err != nil {
		f.t.Fatalf("the first writer: %v", err)
	}
	conn, err := f.database.Pool.Acquire(f.ctx)
	if err != nil {
		f.t.Fatalf("acquire a connection for the second writer: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	nodes, tuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- pgx.BeginFunc(f.ctx, conn, func(tx pgx.Tx) error { return graphstore.Write(f.ctx, tx, nodes, tuples) })
	}()
	if answer, answered := storetest.WaitForQueuedBehind(f.t, first, pid, done); answered {
		f.t.Fatalf("the second writer finished while the first held its write: %v", answer)
	}
	waits := lockstep.WaitingStatement(f.t, f.database, pid)
	if err := first.Commit(f.ctx); err != nil {
		f.t.Fatalf("commit the first writer: %v", err)
	}
	if err := testwait.Receive(f.t, "the second writer to commit", done); err != nil {
		f.t.Fatalf("the second writer: %v", err)
	}
	query := f.query(f.issue(1))
	return race{waits: waits, head: f.head(f.issue(1)), answer: specquery.Digest(specquery.Record(query)), query: query}
}

//nolint:paralleltest // its control clears specquery's head lock, which every write of a requirement or a check reads
func TestADelayedWriterCannotChangeARecordedRevision(t *testing.T) {
	t.Run("the second writer waits for the head and reads what the first committed", func(t *testing.T) {
		f := newFixture(t)
		got := f.race()
		if !strings.Contains(got.waits, headStatement) {
			t.Errorf("the second writer waits at %q, want the head lock (%q)", got.waits, headStatement)
		}
		if len(got.query.Requirements) != 3 {
			t.Fatalf("the query holds %d requirements, want the three written", len(got.query.Requirements))
		}
		if got.head.Revision != 3 || got.head.Digest != got.answer {
			t.Errorf("the head is revision %d with digest %s, want revision 3 with the digest of the three requirements, %s",
				got.head.Revision, got.head.Digest, got.answer)
		}
	})
	t.Run("control: without the head lock the second writer stores what it read before the first committed", func(t *testing.T) {
		specquery.WithoutHeadLock(t)
		f := newFixture(t)
		got := f.race()
		if strings.Contains(got.waits, headStatement) {
			t.Errorf("the second writer waits at the head lock with the lock cleared: %q", got.waits)
		}
		if got.head.Digest == got.answer {
			t.Errorf("without the head lock the head still holds the digest of the three requirements (%s, revision %d): the race this test sets up did not happen, so its first case proves nothing",
				got.head.Digest, got.head.Revision)
		}
	})
}

func requireHead(t *testing.T, f *fixture, step string, revision int64, digest string) {
	t.Helper()
	head := f.head(f.issue(1))
	answer := f.answer(f.issue(1))
	if head.Revision != revision || head.Digest != digest || head.Digest != answer || head.Definition != specquery.Definition {
		t.Errorf("after %s the head is revision %d, digest %s, definition %q; want revision %d, digest %s (the query answers %s), definition %q",
			step, head.Revision, head.Digest, head.Definition, revision, digest, answer, specquery.Definition)
	}
}

func TestEachChangeOfTheSettledRecordAdvancesTheHeadAndChangesItsDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	alone := f.answer(f.issue(1))
	if alone == emptyDigest {
		t.Fatalf("a settled requirement leaves the digest of an empty record")
	}
	requireHead(t, f, "a settled requirement", 1, alone)
	check := f.check(requirement, graphstore.StateSettled, person)
	both := f.answer(f.issue(1))
	if both == alone {
		t.Fatalf("a settled check leaves the digest of the requirement alone")
	}
	requireHead(t, f, "a settled check", 2, both)

	steps := []struct {
		name   string
		write  func() error
		digest string
	}{
		{"an unsettle of the requirement", func() error {
			return f.moved(graphstore.KindRequirement, requirement, graphstore.StateProposed, person)
		}, ""},
		{"a settle of the requirement", func() error {
			return f.moved(graphstore.KindRequirement, requirement, graphstore.StateSettled, person)
		}, both},
		{"a delete of the check", func() error {
			return f.moved(graphstore.KindCheck, check, graphstore.StateGone, person)
		}, alone},
		{"a restore of the check", func() error {
			return f.moved(graphstore.KindCheck, check, graphstore.StateSettled, person)
		}, both},
		{"one delete of the requirement and the check", func() error {
			return f.writeState(graphstore.StateGone, requirement, check)
		}, emptyDigest},
		{"one restore of the requirement and the check", func() error {
			return f.writeState(graphstore.StateSettled, requirement, check)
		}, both},
		{"a person's edit of the check's text", func() error {
			return f.write(nil, []graphstore.Tuple{f.tuple(graphstore.KindCheck, check, graphstore.AttributeText, graphstore.KindValue, "It keeps every order.", person)})
		}, ""},
	}
	revision, before := int64(2), both
	for _, step := range steps {
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		revision++
		want := step.digest
		if want == "" {
			want = f.answer(f.issue(1))
			if want == before {
				t.Errorf("%s leaves the record's digest as it was, %s", step.name, before)
			}
		}
		requireHead(t, f, step.name, revision, want)
		before = want
	}
}

func TestAProposalAdvancesTheHeadButLeavesItsDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	settled := f.answer(f.issue(1))
	requireHead(t, f, "a settled requirement", 1, settled)
	var proposal, check string
	steps := []struct {
		name  string
		write func() error
	}{
		{"an agent's proposed requirement", func() error {
			proposal = uuid.NewString()
			return f.write(f.requirementWrite(proposal, graphstore.StateProposed, agent))
		}},
		{"an agent's proposed check of the settled requirement", func() error {
			check = f.check(requirement, graphstore.StateProposed, agent)
			return nil
		}},
		{"the agent's edit of its proposal", func() error {
			return f.write(nil, []graphstore.Tuple{f.tuple(graphstore.KindRequirement, proposal, graphstore.AttributeText, graphstore.KindValue, "Writes keep the order they came in.", agent)})
		}},
		{"the agent's delete of its proposed check", func() error {
			return f.moved(graphstore.KindCheck, check, graphstore.StateGone, agent)
		}},
		{"the agent's delete of its proposed requirement", func() error {
			return f.moved(graphstore.KindRequirement, proposal, graphstore.StateGone, agent)
		}},
	}
	for index, step := range steps {
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		requireHead(t, f, step.name, int64(index+2), settled)
	}
}

func TestATupleTheRecordDoesNotWriteLeavesTheDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	settled := f.answer(f.issue(1))
	requireHead(t, f, "a settled requirement", 1, settled)
	if err := f.write(nil, []graphstore.Tuple{
		f.tuple(graphstore.KindRequirement, requirement, "informed_by", graphstore.KindComment, f.source, person),
	}); err != nil {
		t.Fatalf("name a comment that informed the requirement: %v", err)
	}
	requireHead(t, f, "an informed_by tuple of the settled requirement", 2, settled)
	query := f.query(f.issue(1))
	if len(query.Requirements) != 1 || !slices.ContainsFunc(query.Requirements[0].Tuples, func(tuple specquery.Tuple) bool { return tuple.Kind == "informed_by" }) {
		t.Fatalf("the query holds no informed_by tuple of the requirement (%d requirements): the write this test rests on did not happen", len(query.Requirements))
	}
}

func TestOnlyAWriteOfARequirementOrACheckMakesAHead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	block := f.node("block", specProject+"/plan#a", graphstore.StateLive, person)
	block.Attributes = nil
	if err := f.write([]graphstore.Node{block}, []graphstore.Tuple{
		f.tuple("block", block.ID, graphstore.TuplePartOf, graphstore.KindIssue, f.issue(2), person),
	}); err != nil {
		t.Fatalf("write a block of the second issue: %v", err)
	}
	f.requirement(graphstore.StateSettled, person)
	if head, found, err := specquery.ReadHead(f.ctx, f.database.Pool, f.issue(2)); err != nil || found {
		t.Errorf("the second issue, which holds no requirement or check, has a head: %+v, %t, %v", head, found, err)
	}
	requireHead(t, f, "a requirement of the first issue", 1, f.answer(f.issue(1)))
}

func TestACallersBatchRefusesARequirement(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := uuid.NewString()
	nodes, tuples := f.requirementWrite(id, graphstore.StateSettled, person)
	err := f.commit(func(tx pgx.Tx) error {
		return store.RunWrite(f.ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueWrite(b, nodes, tuples)
			return nil
		})
	})
	if err == nil || !strings.Contains(err.Error(), "never by a write queued on its caller's batch") {
		t.Errorf("a requirement queued on its caller's batch: %v, want the refusal of a write outside Write", err)
	}
	if _, found, err := graphstore.ReadAnyNode(f.ctx, f.database.Pool, graphstore.KindRequirement, id); err != nil || found {
		t.Errorf("the refused requirement is stored: %t, %v", found, err)
	}
}

func TestEveryAttributeOfARequirementOrACheckHasAPlaceInTheRecord(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{graphstore.KindRequirement, graphstore.KindCheck} {
		attributes, known := pmdoc.BlockTypeAttributes(kind)
		if !known {
			t.Fatalf("the block schema has no %s block", kind)
		}
		order := specquery.AttributeOrder(kind)
		if len(attributes) == 0 || len(order) == 0 {
			t.Fatalf("the %s block has %d attributes and the record orders %d: the check reads nothing", kind, len(attributes), len(order))
		}
		for _, attribute := range attributes {
			if !slices.Contains(order, attribute.Name) && !slices.Contains(specquery.RecordedTupleKinds(), attribute.Name) {
				t.Errorf("the %s attribute %s has no place in specquery.AttributeOrder: append it there, after the attributes the order already holds, so no record that holds none of its values changes",
					kind, attribute.Name)
			}
		}
	}
}

func TestNoRecordedAttributeNameIsARecordedTupleKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{graphstore.KindRequirement, graphstore.KindCheck} {
		for _, name := range specquery.AttributeOrder(kind) {
			if slices.Contains(specquery.RecordedTupleKinds(), name) {
				t.Errorf("the %s value %s and the recorded tuple kind %s share a name, so a value and a tuple can write the same bytes in the record", kind, name, name)
			}
		}
	}
}

func TestTheRecordWritesEachSettledNodeByTheLengthOfEachField(t *testing.T) {
	t.Parallel()
	requirement := specquery.Node{
		Kind: "requirement", ID: "r1", State: "settled", Supertag: "requirement", ParentKind: "comment", ParentID: "c1",
		Rank: "n", Text: "Keep it.", Tuples: []specquery.Tuple{{Kind: "of_issue", ToKind: "issue", ToID: "SPEC-1"}, {Kind: "part_of", ToKind: "comment", ToID: "c1"}},
	}
	check := specquery.Node{
		Kind: "check", ID: "k1", State: "settled", Supertag: "check", ParentKind: "requirement", ParentID: "r1",
		Text: "Run it.", Values: []specquery.Value{{Name: "surface", Value: "cli"}},
		Tuples: []specquery.Tuple{{Kind: "serves", ToKind: "requirement", ToID: "r1"}},
	}
	proposed := check
	proposed.ID, proposed.State = "k2", "proposed"
	query := specquery.Query{Issue: "SPEC-1", Requirements: []specquery.Node{requirement}, Checks: []specquery.Node{proposed, check}}
	want := "2 r111 requirement2 c11 n8 Keep it." +
		"2 k15 check2 r10 7 surface3 cli7 Run it.6 serves2 r1"
	if got := string(specquery.Record(query)); got != want {
		t.Errorf("the record is\n%q\nwant\n%q", got, want)
	}
	informed := query
	informed.Requirements = []specquery.Node{requirement}
	informed.Requirements[0].Tuples = append(slices.Clone(requirement.Tuples), specquery.Tuple{Kind: "informed_by", ToKind: "comment", ToID: "c2"})
	if got := string(specquery.Record(informed)); got != want {
		t.Errorf("an informed_by tuple of a settled requirement changes the record to\n%q\nwant it as it was,\n%q", got, want)
	}
	moved := check
	moved.Values = []specquery.Value{{Name: "run", Value: "cli"}}
	if bytes.Equal(specquery.Record(specquery.Query{Checks: []specquery.Node{check}}), specquery.Record(specquery.Query{Checks: []specquery.Node{moved}})) {
		t.Errorf("a check whose surface is cli and one whose run is cli write the same record")
	}
	if got := specquery.Digest(nil); got != emptyDigest {
		t.Errorf("the digest of an empty record is %s, want the sha256 of no bytes, %s", got, emptyDigest)
	}
}

func TestReconcileBringsEveryHeadToItsIssuesRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.database.Pool.Exec(f.ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-3', $1, 3, 'A third issue', '{"kind":"user","id":"alice"}', 'p')
	`, specProject); err != nil {
		t.Fatalf("create the third issue: %v", err)
	}
	writeOn := func(issue string) {
		t.Helper()
		var comment string
		if err := f.database.Pool.QueryRow(f.ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text
		`, issue).Scan(&comment); err != nil {
			t.Fatalf("create a comment on %s: %v", issue, err)
		}
		nodes, tuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
		tuples[0].ToID, tuples[1].ToID = issue, comment
		if err := f.write(nodes, tuples); err != nil {
			t.Fatalf("write a settled requirement of %s: %v", issue, err)
		}
	}
	stale, headless, kept := f.issue(1), f.issue(2), f.issue(3)
	for _, issue := range []string{stale, headless, kept} {
		writeOn(issue)
	}
	staleBefore, keptBefore := f.head(stale), f.head(kept)
	if _, err := f.database.Pool.Exec(f.ctx, `update spec_query_heads set digest = $2 where issue_key = $1`, stale, emptyDigest); err != nil {
		t.Fatalf("leave the head of %s stale: %v", stale, err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `delete from spec_query_heads where issue_key = $1`, headless); err != nil {
		t.Fatalf("remove the head of %s: %v", headless, err)
	}
	reconciled, err := specquery.Reconcile(f.ctx, f.database.Pool)
	if err != nil {
		t.Fatalf("reconcile the heads: %v", err)
	}
	if want := []string{stale, headless}; !slices.Equal(reconciled, want) {
		t.Errorf("Reconcile answered %v, want %v", reconciled, want)
	}
	if got := f.head(stale); got.Revision != staleBefore.Revision+1 || got.Digest != f.answer(stale) || got.Digest != staleBefore.Digest {
		t.Errorf("the stale head of %s is revision %d, digest %s; want revision %d and its record's digest %s",
			stale, got.Revision, got.Digest, staleBefore.Revision+1, f.answer(stale))
	}
	if got := f.head(headless); got.Revision != 1 || got.Digest != f.answer(headless) || got.Definition != specquery.Definition {
		t.Errorf("the made head of %s is revision %d, digest %s, definition %q; want revision 1, digest %s, definition %q",
			headless, got.Revision, got.Digest, got.Definition, f.answer(headless), specquery.Definition)
	}
	if got := f.head(kept); got != keptBefore {
		t.Errorf("control: the head of %s, which matched its record, changed from %+v to %+v", kept, keptBefore, got)
	}
	again, err := specquery.Reconcile(f.ctx, f.database.Pool)
	if err != nil || len(again) != 0 {
		t.Errorf("control: a second Reconcile answered %v (%v), want no issue once every head matches its record", again, err)
	}
}
