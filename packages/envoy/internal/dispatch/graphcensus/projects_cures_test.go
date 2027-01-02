package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestEachIncompleteLineNamesItsCure(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CURE', 'Cures', 'alice'), ('OTHR', 'Other', 'alice')
	`); err != nil {
		t.Fatalf("seed the projects: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, created_at)
		values ('CURE-1', 'CURE', 1, 'Unscoped', '{"kind":"user","id":"alice"}', 'U', $1),
		       ('CURE-2', 'CURE', 2, 'Differs', '{"kind":"user","id":"alice"}', 'V', $1)
	`, at); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("CURE-1", "", alice, at),
			graphstore.IssueNode("CURE-2", "OTHR", alice, at),
		}, nil)
	}); err != nil {
		t.Fatalf("write the two issues' nodes: %v", err)
	}
	unscoped := "issue CURE-1: unscoped" + writerCure
	differs := "issue CURE-2: differs" + differsCure
	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if want := []string{unscoped, differs}; !slices.Equal(incomplete, want) {
		t.Fatalf("ProjectIncomplete answers %q, want %q", incomplete, want)
	}
}

func TestTheProjectCensusNamesAFileBetweenARefusedPartyMissing(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIdentityIssue(t, database, created, alice)
	facts.LetRowsDiffer(t, database.Pool)
	var badRef string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ('ses bad', 'notes-md', 'Notes', 'file', '{"kind":"session","id":"ses bad"}', $1)
		returning ref_key
	`, created).Scan(&badRef); err != nil {
		t.Fatalf("write the conversation file whose session holds white space: %v", err)
	}
	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if !slices.Contains(incomplete, "artifact "+badRef+": missing"+refusedCure) {
		t.Errorf("ProjectIncomplete answers %q, want it to name the file missing, its party refused", incomplete)
	}
}
