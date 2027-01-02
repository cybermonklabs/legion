package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestARowWhoseNodeIsGoneIsNamed(t *testing.T) {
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
	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if want := []string{"artifact GONE-1/notes-md: gone" + writerCure}; !slices.Equal(incomplete, want) {
		t.Errorf("ProjectIncomplete answers %v, want %v", incomplete, want)
	}
}

func TestTheGoneNodeOfARetiredDocumentIsNoFinding(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedGoneRow(t, database, time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
		select id, now(), now() from artifacts where ref_key = 'GONE-1/notes-md'
	`); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("ProjectIncomplete answers %q, want none: the document is retired, so its node is gone", incomplete)
	}
}

const laterObjectState = "proposed"

func TestANodeAtALaterReleasesStateIsPresent(t *testing.T) {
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
