package specanswer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specanswer"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const specProject = "SPEC"

var person = model.BrowserActor("alice")

type fixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	at       time.Time
	issue    string
	source   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), database: storetest.Open(t), at: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), issue: specProject + "-1"}
	if _, err := f.database.Pool.Exec(f.ctx, `insert into projects (key, name, default_assignee) values ($1, 'Spec', 'alice')`, specProject); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'The spec', '{"kind":"user","id":"alice"}', 'n')`, f.issue, specProject); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	if err := f.database.Pool.QueryRow(f.ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text
	`, f.issue).Scan(&f.source); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	return f
}

func (f *fixture) node(kind, id, state string) graphstore.Node {
	f.at = f.at.Add(time.Minute)
	return graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: state, Project: specProject,
		Attributes: graphstore.NoAttributes{}, MadeAt: f.at, MadeBy: person, SourceEvent: graphstore.NoEvent, Changed: true,
	}
}

func (f *fixture) tuple(fromKind, fromID, kind, toKind, toID string) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: fromKind, FromID: fromID, Kind: kind, ToKind: toKind, ToID: toID,
		At: f.at, Who: person, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
}

func (f *fixture) write(nodes []graphstore.Node, tuples []graphstore.Tuple) {
	f.t.Helper()
	if err := pgx.BeginFunc(f.ctx, f.database.Pool, func(tx pgx.Tx) error { return graphstore.Write(f.ctx, tx, nodes, tuples) }); err != nil {
		f.t.Fatalf("write %d nodes and %d tuples: %v", len(nodes), len(tuples), err)
	}
}

func (f *fixture) requirement(state, rank, text string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.write([]graphstore.Node{f.node(graphstore.KindRequirement, id, state)}, []graphstore.Tuple{
		f.tuple(graphstore.KindRequirement, id, graphstore.TupleOfIssue, graphstore.KindIssue, f.issue),
		f.tuple(graphstore.KindRequirement, id, graphstore.TuplePartOf, graphstore.KindComment, f.source),
		f.tuple(graphstore.KindRequirement, id, graphstore.AttributeRank, graphstore.KindValue, rank),
		f.tuple(graphstore.KindRequirement, id, graphstore.AttributeText, graphstore.KindValue, text),
	})
	return id
}

func (f *fixture) check(requirement string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.write([]graphstore.Node{f.node(graphstore.KindCheck, id, graphstore.StateSettled)}, []graphstore.Tuple{
		f.tuple(graphstore.KindCheck, id, graphstore.TupleOfIssue, graphstore.KindIssue, f.issue),
		f.tuple(graphstore.KindCheck, id, graphstore.TuplePartOf, graphstore.KindRequirement, requirement),
		f.tuple(graphstore.KindCheck, id, graphstore.TupleServes, graphstore.KindRequirement, requirement),
		f.tuple(graphstore.KindCheck, id, "surface", graphstore.KindValue, "cli"),
		f.tuple(graphstore.KindCheck, id, graphstore.AttributeText, graphstore.KindValue, "It keeps the order."),
	})
	return id
}

func (f *fixture) shaped(block, requirement string) {
	f.t.Helper()
	node := f.node("block", block, graphstore.StateLive)
	f.write([]graphstore.Node{node}, []graphstore.Tuple{f.tuple(node.Kind, node.ID, "shaped", graphstore.KindRequirement, requirement)})
}

func (f *fixture) editSource(body string) {
	f.t.Helper()
	if err := pgx.BeginFunc(f.ctx, f.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.ctx, `update comments set body = $2 where id = $1::uuid`, f.source, body); err != nil {
			return err
		}
		return specquery.Touch(f.ctx, tx, []string{graphstore.KindComment}, []string{f.source})
	}); err != nil {
		f.t.Fatalf("edit the comment: %v", err)
	}
}

func (f *fixture) read() specanswer.Answer {
	f.t.Helper()
	var answer specanswer.Answer
	if err := pgx.BeginTxFunc(f.ctx, f.database.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		answer, _, err = specanswer.ReadAnswer(f.ctx, tx, f.issue)
		return err
	}); err != nil {
		f.t.Fatalf("read the requirements of %s: %v", f.issue, err)
	}
	return answer
}

func (f *fixture) take() specanswer.Snapshot {
	f.t.Helper()
	var snapshot specanswer.Snapshot
	if err := pgx.BeginFunc(f.ctx, f.database.Pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		snapshot, found, err = specanswer.TakeSnapshot(f.ctx, tx, f.issue)
		if err == nil && !found {
			err = fmt.Errorf("%s has no head", f.issue)
		}
		return err
	}); err != nil {
		f.t.Fatalf("take the snapshot of %s: %v", f.issue, err)
	}
	return snapshot
}

func TestTheRequirementsReadGivesParentWordsDecisionsAndChecks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settled := f.requirement(graphstore.StateSettled, "n", "Writes keep their order.")
	check := f.check(settled)
	proposed := f.requirement(graphstore.StateProposed, "t", "Reads see every write.")
	f.shaped(specProject+"/plan#a", settled)
	got := f.read()
	head, _, err := specquery.ReadHead(f.ctx, f.database.Pool, f.issue)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	if got.Revision != head.Revision || got.Revision != 4 || got.Digest != head.Digest || got.Definition != specquery.Definition {
		t.Errorf("the read gives revision %d, digest %s, definition %q; the head holds revision %d (want 4), digest %s",
			got.Revision, got.Digest, got.Definition, head.Revision, head.Digest)
	}
	addresses := []string{}
	for _, requirement := range got.Requirements {
		addresses = append(addresses, requirement.Address)
	}
	if want := []string{"dispatch://requirement/" + settled, "dispatch://requirement/" + proposed}; !slices.Equal(addresses, want) {
		t.Fatalf("the read gives the requirements %v, want %v", addresses, want)
	}
	first := got.Requirements[0]
	if first.Parent.Address != "dispatch://comment/"+f.source || first.Parent.Kind != graphstore.KindComment ||
		first.Parent.Words != "Keep the order." || first.Parent.Author == nil || first.Parent.Author.ID != "alice" {
		t.Errorf("the settled requirement's parent is %+v, want the comment %s by alice that says %q", first.Parent, f.source, "Keep the order.")
	}
	if want := []string{"dispatch://block/" + specProject + "/plan#a"}; !slices.Equal(first.Decisions, want) {
		t.Errorf("the settled requirement's decisions are %v, want %v", first.Decisions, want)
	}
	if len(first.Checks) != 1 || first.Checks[0].Address != "dispatch://check/"+check ||
		!slices.Equal(first.Checks[0].Serves, []string{"dispatch://requirement/" + settled}) || string(first.Checks[0].Result) != "" {
		t.Errorf("the settled requirement's checks are %+v, want the check %s that serves it, with no result", first.Checks, check)
	}
	if second := got.Requirements[1]; second.State != graphstore.StateProposed || len(second.Checks) != 0 || len(second.Decisions) != 0 {
		t.Errorf("the proposed requirement reads %+v, want it proposed with no check and no decision", second)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode the read: %v", err)
	}
	var shape struct {
		Requirements []struct {
			Checks []map[string]json.RawMessage `json:"checks"`
		} `json:"requirements"`
	}
	if err := json.Unmarshal(encoded, &shape); err != nil || len(shape.Requirements) == 0 || len(shape.Requirements[0].Checks) == 0 ||
		string(shape.Requirements[0].Checks[0]["result"]) != "null" {
		t.Errorf("the encoded read's check has no result null (%v): %s", err, encoded)
	}
}

func TestAStoredSnapshotNeverChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settled := f.requirement(graphstore.StateSettled, "n", "Writes keep their order.")
	f.check(settled)
	first := f.take()
	again := f.take()
	if again.Revision != first.Revision || !again.TakenAt.Equal(first.TakenAt) || string(again.Answer) != string(first.Answer) {
		t.Fatalf("a second snapshot at revision %d answers revision %d taken at %s, want the stored one taken at %s",
			first.Revision, again.Revision, again.TakenAt, first.TakenAt)
	}
	f.editSource("Keep every order.")
	f.requirement(graphstore.StateProposed, "t", "Reads see every write.")
	f.shaped(specProject+"/plan#a", settled)
	current := f.read()
	if current.Revision != first.Revision+3 || current.Requirements[0].Parent.Words != "Keep every order." || len(current.Requirements) != 2 {
		t.Fatalf("after an edit of the parent, a proposal and a decision the read gives revision %d, words %q and %d requirements; "+
			"want revision %d, the new words and 2: the writes this test rests on did not happen",
			current.Revision, current.Requirements[0].Parent.Words, len(current.Requirements), first.Revision+3)
	}
	stored, found, err := specanswer.ReadSnapshot(f.ctx, f.database.Pool, f.issue, first.Revision)
	if err != nil || !found {
		t.Fatalf("read the snapshot of revision %d: found %v, %v", first.Revision, found, err)
	}
	if string(stored.Answer) != string(first.Answer) || string(stored.Record) != string(first.Record) || stored.Digest != first.Digest {
		t.Errorf("the snapshot of revision %d changed after later writes:\n%s\nwant\n%s", first.Revision, stored.Answer, first.Answer)
	}
	var answer specanswer.Answer
	if err := json.Unmarshal(stored.Answer, &answer); err != nil {
		t.Fatalf("decode the stored answer: %v", err)
	}
	if answer.Revision != first.Revision || answer.Requirements[0].Parent.Words != "Keep the order." || len(answer.Requirements) != 1 ||
		len(answer.Requirements[0].Decisions) != 0 || stored.AnswerVersion != specanswer.AnswerVersion {
		t.Errorf("the stored answer of revision %d reads %+v (version %d), want the words, requirements and decisions it was taken with",
			first.Revision, answer, stored.AnswerVersion)
	}
	later := f.take()
	if later.Revision != current.Revision || later.Digest != current.Digest {
		t.Errorf("a snapshot after the writes is revision %d, digest %s; want the current revision %d, digest %s",
			later.Revision, later.Digest, current.Revision, current.Digest)
	}
	if _, found, err := specanswer.ReadSnapshot(f.ctx, f.database.Pool, f.issue, first.Revision+1); err != nil || found {
		t.Errorf("a revision no snapshot recorded reads found %v, %v; want none stored", found, err)
	}
}

func TestAnIssueWithNoRequirementHasNoSnapshot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := pgx.BeginFunc(f.ctx, f.database.Pool, func(tx pgx.Tx) error {
		_, found, err := specanswer.TakeSnapshot(f.ctx, tx, f.issue)
		if err == nil && found {
			err = fmt.Errorf("took a snapshot of an issue with no head")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.Revision != 0 || len(got.Requirements) != 0 || got.Digest != specquery.Digest(nil) {
		t.Errorf("an issue with no requirement reads revision %d, %d requirements, digest %s; want revision 0, none, the empty record's digest",
			got.Revision, len(got.Requirements), got.Digest)
	}
}
