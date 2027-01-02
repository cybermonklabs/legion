package specquery_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	specProject = "SPEC"
	emptyDigest = "sha256:2dd5c9a0cd7f1ba79d10f5bebaad7c9c7b5ae7ccc6b76c394a8a1e8af2237bf8"
)

var (
	person = modeltest.BrowserActor("alice")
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
	nodeType, declared := graphstore.DeclaredType(kind, kind)
	if !declared {
		f.t.Fatalf("the store declares no node type %s", kind)
	}
	return graphstore.Node{
		Type: nodeType, ID: id, Visibility: graphstore.VisibilityProject, State: state, Project: specProject,
		Attributes: graphstore.NoAttributes{}, MadeAt: f.tick(), MadeBy: who, SourceEvent: graphstore.NoEvent, Changed: true,
	}
}

func (f *fixture) tuple(fromKind, fromID, kind, toKind, toID string, who model.Actor) graphstore.Tuple {
	tuple := graphstore.Tuple{
		FromKind: fromKind, FromID: fromID, ToKind: toKind, ToID: toID,
		At: f.at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
	if toKind == graphstore.KindValue {
		tuple.Attribute = kind
		return tuple
	}
	link, declared := graphstore.DeclaredLink(kind)
	if !declared {
		f.t.Fatalf("the store declares no link %s", kind)
	}
	tuple.Kind = link
	return tuple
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

func requireHead(t *testing.T, f *fixture, step string, revision int64, digest string) {
	t.Helper()
	head := f.head(f.issue(1))
	answer := f.answer(f.issue(1))
	if head.Revision != revision || head.Digest != digest || head.Digest != answer {
		t.Errorf("after %s the head is revision %d, digest %s; want revision %d, digest %s (the query answers %s)",
			step, head.Revision, head.Digest, revision, digest, answer)
	}
}

func (f *fixture) values(issue, name string) int {
	f.t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4`,
		graphstore.KindIssue, issue, name, graphstore.KindValue).Scan(&count); err != nil {
		f.t.Fatalf("count the %s values of %s: %v", name, issue, err)
	}
	return count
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

func TestAReadAtTheCutOfTheWritesTransactionFindsTheHeadItLeft(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var cut time.Time
	nodes, tuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
	if err := f.commit(func(tx pgx.Tx) error {
		if err := graphstore.Write(f.ctx, tx, nodes, tuples); err != nil {
			return err
		}
		return tx.QueryRow(f.ctx, `select now()`).Scan(&cut)
	}); err != nil {
		t.Fatalf("write a settled requirement: %v", err)
	}
	head := f.head(f.issue(1))
	for _, name := range []string{specquery.ValueRevision, specquery.ValueDigest} {
		var stated *string
		if err := f.database.Pool.QueryRow(f.ctx, `select (select case when t.asserted then t.to_id end from graph_tuples t
			where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_kind = $4 and t.at <= $5
			order by t.seq desc limit 1)`, graphstore.KindIssue, f.issue(1), name, graphstore.KindValue, cut).Scan(&stated); err != nil {
			t.Fatalf("read the %s of %s at the cut %s: %v", name, f.issue(1), cut, err)
		}
		want := head.Digest
		if name == specquery.ValueRevision {
			want = fmt.Sprint(head.Revision)
		}
		if stated == nil || *stated != want {
			t.Errorf("at the cut of its write's transaction, %s, %s reads %s = %v, want %s: the write's head is stamped after its transaction's time",
				cut.UTC().Format(time.RFC3339Nano), f.issue(1), name, stated, want)
		}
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
	if revisions, digests := f.values(f.issue(1), specquery.ValueRevision), f.values(f.issue(1), specquery.ValueDigest); revisions != len(steps)+1 || digests != 1 {
		t.Errorf("after %d writes that left the digest, the issue's node holds %d revision values and %d digest values, want %d and 1: every write appends the revision, and only one that changes the digest appends the digest",
			len(steps)+1, revisions, digests, len(steps)+1)
	}
}

type statements struct {
	mu   sync.Mutex
	sent []string
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data.SQL)
	return ctx
}

func (s *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statements) reads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, sql := range s.sent {
		if sql == specquery.NodesSQLForTest {
			count++
		}
	}
	s.sent = nil
	return count
}

func TestOnlyAWriteThatTouchesASettledNodeReadsTheRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	proposal := uuid.NewString()
	if err := f.write(f.requirementWrite(proposal, graphstore.StateProposed, agent)); err != nil {
		t.Fatalf("write the agent's proposal: %v", err)
	}
	sent := &statements{}
	pool := storetest.Traced(t, f.database.Pool, sent, nil)
	edit := func(id string, who model.Actor, words string) int {
		t.Helper()
		sent.reads()
		if err := pgx.BeginFunc(f.ctx, pool, func(tx pgx.Tx) error {
			return graphstore.Write(f.ctx, tx, nil, []graphstore.Tuple{f.tuple(graphstore.KindRequirement, id, graphstore.AttributeText, graphstore.KindValue, words, who)})
		}); err != nil {
			t.Fatalf("edit the words of %s: %v", id, err)
		}
		return sent.reads()
	}
	if reads := edit(proposal, agent, "Writes keep the order they came in."); reads != 0 {
		t.Errorf("the agent's edit of its proposal read the issue's query %d times, want none: a write that touches no settled node leaves the record", reads)
	}
	if reads := edit(requirement, person, "Writes keep every order."); reads != 1 {
		t.Errorf("a person's edit of the settled requirement read the issue's query %d times, want once, for the digest", reads)
	}
	requireHead(t, f, "the two edits", 4, f.answer(f.issue(1)))
}

func TestATupleOrValueTheRecordDoesNotWriteLeavesTheDigest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	requirement := f.requirement(graphstore.StateSettled, person)
	check := f.check(requirement, graphstore.StateSettled, person)
	settled := f.answer(f.issue(1))
	requireHead(t, f, "a settled requirement and its check", 2, settled)
	if err := f.write(nil, []graphstore.Tuple{
		f.tuple(graphstore.KindRequirement, requirement, graphstore.TupleInformedBy, graphstore.KindComment, f.source, person),
	}); err != nil {
		t.Fatalf("name a comment that informed the requirement: %v", err)
	}
	requireHead(t, f, "an informed_by tuple of the settled requirement", 3, settled)
	var informed int
	if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from graph_tuples where from_id = $1 and kind = $2`,
		requirement, graphstore.TupleInformedBy).Scan(&informed); err != nil || informed != 1 {
		t.Fatalf("the store holds %d informed_by tuples of the requirement (%v): the write this test rests on did not happen", informed, err)
	}
	query := f.query(f.issue(1))
	if len(query.Checks) != 1 || query.Checks[0].ID != check || !slices.Equal(query.Checks[0].Values, []specquery.Value{{Name: "surface", Value: "cli"}}) {
		t.Fatalf("the query's checks are %+v, want the one check with its surface as its only recorded value", query.Checks)
	}
	if got := query.Checks[0].Serves; !slices.Equal(got, []string{requirement}) {
		t.Errorf("the check serves %v, want the requirement %s", got, requirement)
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

func TestTheRecordWritesEachSettledNodeByTheLengthOfEachField(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	requirement := specquery.Node{
		Kind: "requirement", ID: "r1", State: "settled", Supertag: "requirement", ParentKind: "comment", ParentID: "c1",
		Place: "n", Text: "Keep it.", Created: at,
	}
	check := specquery.Node{
		Kind: "check", ID: "k1", State: "settled", Supertag: "check", ParentKind: "requirement", ParentID: "r1",
		Text: "Run it.", Values: []specquery.Value{{Name: "surface", Value: "cli"}, {Name: "run", Value: "go test"}},
		Serves: []string{"r1"}, Created: at.Add(time.Minute),
	}
	proposed := check
	proposed.ID, proposed.State = "k2", "proposed"
	unserving := check
	unserving.ID, unserving.Serves, unserving.Values, unserving.Created = "k3", []string{"r0"}, nil, at
	settled := func(nodes ...specquery.Node) []specquery.Held {
		held := make([]specquery.Held, len(nodes))
		for index, node := range nodes {
			held[index] = specquery.Held{Node: node}
		}
		return held
	}
	query := specquery.Query{Issue: "SPEC-1", Requirements: settled(requirement), Checks: settled(unserving, proposed, check)}
	want := "12 spec-query/1" +
		"25 dispatch://requirement/r111 requirement21 dispatch://comment/c11 n1 08 Keep it.1 0" +
		"19 dispatch://check/k15 check25 dispatch://requirement/r10 1 23 run7 go test7 surface3 cli7 Run it.1 125 dispatch://requirement/r1" +
		"19 dispatch://check/k35 check25 dispatch://requirement/r10 1 07 Run it.1 125 dispatch://requirement/r0"
	if got := string(specquery.Record(query)); got != want {
		t.Errorf("the record is\n%q\nwant\n%q", got, want)
	}
	changed := query
	changed.Checks = settled(unserving, check)
	changed.Checks[1].Change = &proposed
	if got := string(specquery.Record(changed)); got != want {
		t.Errorf("a change that waits beside a settled check changes the record to\n%q\nwant it as it was,\n%q", got, want)
	}
	moved := check
	moved.Values = []specquery.Value{{Name: "when", Value: "cli"}, {Name: "run", Value: "go test"}}
	if bytes.Equal(specquery.Record(specquery.Query{Checks: settled(check)}), specquery.Record(specquery.Query{Checks: settled(moved)})) {
		t.Errorf("a check whose surface is cli and one whose when is cli write the same record")
	}
	if got := specquery.Digest(specquery.Record(specquery.Query{})); got != emptyDigest {
		t.Errorf("the digest of a record with no node is %s, want sha256: and the SHA-256 of its definition field, %s", got, emptyDigest)
	}
}
