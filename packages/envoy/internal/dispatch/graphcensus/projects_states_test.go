package graphcensus

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestARowWhoseNodeIsGoneIsNamedAndTheBackfillMakesItLive(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedGoneRow(t, database, created, alice)

	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census: %v", err)
	}
	for _, kind := range census {
		want := int64(0)
		if kind.Kind == graphstore.KindArtifact {
			want = 1
		}
		if kind.Gone != want || kind.Findings() != want {
			t.Errorf("the census reads %+v for %s, want gone=%d and that many findings", kind, kind.Kind, want)
		}
	}
	incomplete, err := ProjectComplete(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if want := []string{"artifact GONE-1/notes-md: gone" + backfillCure}; !slices.Equal(incomplete, want) {
		t.Errorf("ProjectComplete answers %v, want %v", incomplete, want)
	}

	report, err := Backfill(ctx, database, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	if done := reportedKind(t, report, graphstore.KindArtifact); done.Nodes != 1 || done.Tuples != 1 {
		t.Errorf("the backfill reports %+v for documents, want one node and the one state tuple it appended", done)
	}
	requireComplete(t, ctx, database, "after the backfill")
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "GONE-1/notes-md")
	if err != nil || !held || node.State != graphstore.StateLive {
		t.Fatalf("after the backfill the document's node is %+v (held %t, %v), want live", node, held, err)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, "GONE-1/notes-md", graphstore.AttributeState)
	if err != nil || len(history) == 0 {
		t.Fatalf("read the state history: %d tuple(s), %v", len(history), err)
	}
	newest := history[len(history)-1]
	if newest.ToID != graphstore.StateLive || newest.SourceEvent != graphstore.NoEvent || !newest.At.Equal(created) || newest.Who.ID != alice.ID {
		t.Errorf("the newest state tuple is %+v, want live at the sentinel, dated at the row's created_at %s and by its author", newest, created)
	}
}

func TestTheGoneNodeOfARetiredDocumentIsNoFindingAndTheBackfillLeavesItGone(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedGoneRow(t, database, time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
		select id, now(), now() from artifacts where ref_key = 'GONE-1/notes-md'
	`); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	requireComplete(t, ctx, database, "before the backfill")
	if _, err := Backfill(ctx, database, &bytes.Buffer{}); err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	requireComplete(t, ctx, database, "after the backfill")
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "GONE-1/notes-md")
	if err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("after the backfill the retired document's node is %+v (held %t, %v), want it gone", node, held, err)
	}
}

func TestARowMadeAgainAtAnAddressTakesNoVisibilityOfTheRowBefore(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	seedGoneRow(t, database, created, model.Actor{Kind: "user", ID: "alice"})
	removed, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "GONE-1/notes-md")
	if err != nil || !held {
		t.Fatalf("read the removed document's node: held %t, %v", held, err)
	}
	removed.MadeAt = created.Add(-time.Minute)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphseedtest.SeedAuthorOnly(ctx, tx, removed)
	}); err != nil {
		t.Fatalf("reserve the removed document's node for its author: %v", err)
	}

	if _, err := Backfill(ctx, database, &bytes.Buffer{}); err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	requireComplete(t, ctx, database, "after the backfill")
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "GONE-1/notes-md")
	if err != nil || !held || node.State != graphstore.StateLive || node.Visibility != graphstore.VisibilityProject {
		t.Errorf("after the backfill the new document's node is %+v (held %t, %v), want live and %s, as its own row makes it",
			node, held, err, graphstore.VisibilityProject)
	}
}

func TestTheObjectBackfillWritesNoNodeForARowRemovedWhileItRead(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('RACE', 'Race', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('RACE-1', 'RACE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('RACE-1', 'RACE', 'notes-md', 'Notes', 'doc', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed a document with no node: %v", err)
	}
	kind := objectKindOf(t, graphstore.KindArtifact)
	nodes, err := readObjectNodes(ctx, database, kind.kind, kind.read, kind.start, backfillBatch)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("read the document naming no node: %d node(s), %v; want 1", len(nodes), err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where ref_key = 'RACE-1/notes-md'`); err != nil {
		t.Fatalf("remove the document: %v", err)
	}
	written, err := writeObjectBatch(ctx, database, kind, nodes)
	if err != nil {
		t.Fatalf("write the batch: %v", err)
	}
	if written.Rows != 0 || written.Nodes != 0 {
		t.Errorf("the batch wrote %+v, want no row and no node for a row removed after it read it", written)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "RACE-1/notes-md"); err != nil || (held && node.State == graphstore.StateLive) {
		t.Errorf("after the batch the removed document's node is %+v (held %t, %v), want gone or none", node, held, err)
	}
	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census: %v", err)
	}
	for _, report := range census {
		if report.Orphaned != 0 {
			t.Errorf("the census reads %+v for %s, want no orphaned node", report, report.Kind)
		}
	}
}

func TestTheObjectBackfillWritesNoNodeForARowReplacedWhileItRead(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	first := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('REPL', 'Replaced', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('REPL-1', 'REPL', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the project and the issue: %v", err)
	}
	insertDocument := func(author string, at time.Time) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
			values ('REPL-1', 'REPL', 'notes-md', 'Notes', 'doc', jsonb_build_object('kind', 'user', 'id', $1::text), $2)
		`, author, at); err != nil {
			t.Fatalf("seed %s's document: %v", author, err)
		}
	}
	insertDocument("bob", first)
	kind := objectKindOf(t, graphstore.KindArtifact)
	nodes, err := readObjectNodes(ctx, database, kind.kind, kind.read, kind.start, backfillBatch)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("read the document naming no node: %d node(s), %v; want 1", len(nodes), err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where ref_key = 'REPL-1/notes-md'`); err != nil {
		t.Fatalf("remove bob's document: %v", err)
	}
	insertDocument("carol", second)
	written, err := writeObjectBatch(ctx, database, kind, nodes)
	if err != nil {
		t.Fatalf("write the batch: %v", err)
	}
	if written.Nodes != 0 {
		t.Errorf("the batch wrote %+v, want no node for a row it did not read", written)
	}
	if _, err := Backfill(ctx, database, &bytes.Buffer{}); err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	requireComplete(t, ctx, database, "after the backfill")
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "REPL-1/notes-md")
	if err != nil || !held {
		t.Fatalf("read the node of REPL-1/notes-md: held %t, %v", held, err)
	}
	if node.MadeBy.ID != "carol" || !node.MadeAt.Equal(second) {
		t.Errorf("the node of REPL-1/notes-md is made by %s at %s, want carol at her row's created_at %s", node.MadeBy.ID, node.MadeAt, second)
	}
}

const laterObjectState = "proposed"

func TestANodeAtALaterReleasesStateIsPresentAndTheBackfillKeepsIt(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	const ask = "1a7e0000-0000-4000-8000-000000000001"
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('LATE', 'Late', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('LATE-1', 'LATE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the project and the issue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (id, issue_key, author, question, created_at)
		values ($1, 'LATE-1', '{"kind":"user","id":"alice"}', 'Does it ship?', $2)
	`, ask, at); err != nil {
		t.Fatalf("seed the ask: %v", err)
	}
	issueNode := graphstore.IssueNode("LATE-1", "LATE", alice, at)
	askNode := graphstore.AskNode(ask, "", nil, alice, at)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{issueNode, askNode}, nil); err != nil {
			return err
		}
		issueNode.State, askNode.State = laterObjectState, laterObjectState
		issueNode.Restates, askNode.Restates = false, false
		issueNode.MadeAt, askNode.MadeAt = at.Add(time.Minute), at.Add(time.Minute)
		return graphstore.Write(ctx, tx, []graphstore.Node{issueNode, askNode}, nil)
	}); err != nil {
		t.Fatalf("write the two nodes and mark them %s: %v", laterObjectState, err)
	}

	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census: %v", err)
	}
	for _, kind := range census {
		want := int64(0)
		if kind.Kind == graphstore.KindAsk {
			want = 1
		}
		if kind.Gone != 0 || kind.Orphaned != 0 || kind.Unscoped != want || kind.Findings() != want {
			t.Errorf("the census reads %+v for %s, want no gone or orphaned node, unscoped=%d and that many findings", kind, kind.Kind, want)
		}
	}

	report, err := Backfill(ctx, database, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	if done := reportedKind(t, report, graphstore.KindIssue); done.Nodes != 0 || done.Remaining != 0 || !done.Complete {
		t.Errorf("the backfill reports %+v for issues, want no node and none remaining: the issue's node is there, in its project", done)
	}
	requireComplete(t, ctx, database, "after the backfill")
	for _, node := range []struct{ kind, id string }{{graphstore.KindIssue, "LATE-1"}, {graphstore.KindAsk, ask}} {
		held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, node.kind, node.id)
		if err != nil || !found || held.State != laterObjectState || held.Project != "LATE" {
			t.Errorf("after the backfill the node of %s %s is %+v (held %t, %v), want it %s in project LATE",
				node.kind, node.id, held, found, err, laterObjectState)
		}
	}
}

func seedGoneRow(t *testing.T, database *store.Store, created time.Time, author model.Actor) {
	t.Helper()
	ctx := context.Background()
	earlier := created.Add(-time.Hour)
	gone := graphstore.ArtifactNode("GONE-1/notes-md", "GONE", "", model.Actor{Kind: "user", ID: "bob"}, earlier)
	gone.State = graphstore.StateGone
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{graphstore.IssueNode("GONE-1", "GONE", author, earlier), gone}, nil)
	}); err != nil {
		t.Fatalf("write the issue's node and the removed document's: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('GONE', 'Gone', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('GONE-1', 'GONE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the project and the issue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values ('GONE-1', 'GONE', 'notes-md', 'Notes', 'doc', '{"kind":"user","id":"alice"}', $1)
	`, created); err != nil {
		t.Fatalf("seed the document a build before this one wrote: %v", err)
	}
}

func objectKindOf(t *testing.T, kind string) objectKind {
	t.Helper()
	for _, held := range objectKinds {
		if held.kind == kind {
			return held
		}
	}
	t.Fatalf("the backfill has no object kind %s", kind)
	return objectKind{}
}
