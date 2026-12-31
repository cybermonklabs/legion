package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/jackc/pgx/v5"
)

func anchorDocument(t *testing.T, service *Service, artifactID string) model.AskAnchorArtifact {
	t.Helper()
	var document model.AskAnchorArtifact
	if err := service.store.Pool.QueryRow(context.Background(), `
		select project_key, slug, name, is_primary from artifacts where id = $1
	`, artifactID).Scan(&document.Project, &document.Slug, &document.Name, &document.Primary); err != nil {
		t.Fatalf("read document %q: %v", artifactID, err)
	}
	return document
}

func TestRefreshedAnchorsAnswerOverAnArtifactIDThatDoesNotCast(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	blockDocument := createIssueDocument(t, service.store, 2, "# Block document")
	const canonical, uncastable = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"
	insertAnchorRow(t, service, artifactID, "ask", canonical, "canonical", "brown")
	insertAnchorRow(t, service, artifactID, "ask", uncastable, "uncastable", "brown")
	ctx := context.Background()
	if _, err := service.store.Pool.Exec(ctx, `
		update asks
		set anchor = jsonb_set(anchor, '{artifact_id}', '"not-a-uuid"'), block_artifact_id = $2
		where id = $1
	`, uncastable, blockDocument); err != nil {
		t.Fatalf("store the anchor an earlier release could write: %v", err)
	}

	refreshed, scopes := map[string]model.Ask{}, map[string]string{}
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		unsent, lock, err := lockedAsks(ctx, tx, artifactID)
		if err != nil {
			return err
		}
		written, err := asks.RefreshAnchors(ctx, unsent, lock, []asks.RefreshedAnchor{{ID: canonical, Quote: "red"}, {ID: uncastable, Quote: "red"}}, SettlementActor)
		if err != nil {
			return err
		}
		for _, event := range written {
			payload := event.Event.Payload.(model.AskEventPayload)
			refreshed[payload.ID], scopes[payload.ID] = payload.Ask, payload.ScopeArtifactID
			if err := appendAskEvent(ctx, tx, service.events, event); err != nil {
				return err
			}
		}
		return nil
	})
	ask, read := refreshed[canonical]
	if !read {
		t.Fatal("the canonically anchored refreshed ask was not read")
	}
	want := anchorDocument(t, service, artifactID)
	if ask.AnchorArtifact == nil || *ask.AnchorArtifact != want {
		t.Fatalf("canonically anchored ask's anchor document = %#v, want %#v", ask.AnchorArtifact, want)
	}
	if scopes[canonical] != artifactID {
		t.Fatalf("canonically anchored ask's scope = %q, want its anchor's document %q", scopes[canonical], artifactID)
	}

	ask, read = refreshed[uncastable]
	if !read {
		t.Fatal("the refreshed ask whose anchor artifact_id does not cast was not read")
	}
	if ask.AnchorArtifact != nil {
		t.Fatalf("uncastable anchor ask's anchor document = %#v, want none: its anchor names no document", *ask.AnchorArtifact)
	}
	if ask.BlockArtifact == nil || ask.BlockArtifact.ID != blockDocument {
		t.Fatalf("uncastable anchor ask's block document = %#v, want %q", ask.BlockArtifact, blockDocument)
	}
	if scopes[uncastable] != blockDocument {
		t.Fatalf("uncastable anchor ask's scope = %q, want its block's document %q", scopes[uncastable], blockDocument)
	}
}
