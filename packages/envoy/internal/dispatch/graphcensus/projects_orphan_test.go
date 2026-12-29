package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheProjectCensusNamesALiveNodeWhoseRowIsGone(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	gone := graphstore.ArtifactNode("ORPH-1/removed-md", "ORPH", "", alice, now)
	gone.State = graphstore.StateGone
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("ORPH-1", "ORPH", alice, now),
			graphstore.ArtifactNode("ORPH-1/notes-md", "ORPH", "", alice, now),
			graphstore.AskNode("33333333-3333-4333-8333-000000000001", "ORPH", nil, alice, now),
			graphstore.MessageNode("33333333-3333-4333-8333-000000000002", "ORPH", nil, alice, now),
			gone,
		}, nil)
	}); err != nil {
		t.Fatalf("write the nodes no row stands behind: %v", err)
	}

	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census: %v", err)
	}
	for _, kind := range census {
		want := int64(0)
		if slices.Contains([]string{graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindMessage}, kind.Kind) {
			want = 1
		}
		if kind.Orphaned != want || kind.Findings() != want {
			t.Errorf("the census reads %+v for %s, want orphaned=%d and that many findings", kind, kind.Kind, want)
		}
	}
	incomplete, err := ProjectComplete(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete nodes: %v", err)
	}
	want := []string{
		"artifact ORPH-1/notes-md: orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone",
		"ask 33333333-3333-4333-8333-000000000001: orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone",
		"issue ORPH-1: orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone",
		"message 33333333-3333-4333-8333-000000000002: orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone",
	}
	if !slices.Equal(incomplete, want) {
		t.Errorf("ProjectComplete answers %v, want %v: the four live nodes no row stands behind, each with no in-band cure, and not the gone one", incomplete, want)
	}
}

func TestAnOrphanedNodesLineNamesItsAddressWhole(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	session := `it's$HOME`
	ref := "agent/" + session + "/notes-md"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.ArtifactNode(ref, "", session, model.Actor{Kind: "session", ID: session}, time.Now().UTC()),
		}, nil)
	}); err != nil {
		t.Fatalf("write the conversation file's node no row stands behind: %v", err)
	}
	incomplete, err := ProjectComplete(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete nodes: %v", err)
	}
	if want := []string{"artifact " + ref + ": orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone"}; !slices.Equal(incomplete, want) {
		t.Errorf("ProjectComplete answers %q, want %q", incomplete, want)
	}
}
