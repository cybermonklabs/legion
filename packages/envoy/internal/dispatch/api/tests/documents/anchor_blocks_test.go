//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestQuoteAnchorsRecordBlockAndBlocksCountReferences(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Block anchor", "Introduction.\n\nTarget passage.\n")

	blocks := apitest.DecodeBody[[]apitest.BlockWithReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want introduction and target", blocks)
	}
	target := blocks[1]

	comment := apitest.DecodeBody[apitest.AnchoredRecord](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Target passage"},
		"body":   "Please clarify this.",
	}, "alice"))
	if comment.Anchor.BlockID != target.ID {
		t.Fatalf("comment anchor block_id = %q, want %q", comment.Anchor.BlockID, target.ID)
	}

	ask := apitest.DecodeBody[apitest.AnchoredRecord](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": "spec", "quote": "Target passage"},
		"question": "Is this complete?",
	}, "alice"))
	if ask.Anchor.BlockID != target.ID {
		t.Fatalf("ask anchor block_id = %q, want %q", ask.Anchor.BlockID, target.ID)
	}

	blocks = apitest.DecodeBody[[]apitest.BlockWithReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if got := blocks[1].References; got.Comments != 1 || got.Asks != 1 {
		t.Fatalf("target block references = %#v, want one comment and one ask", got)
	}
}

func TestQuoteAnchorAcrossTopLevelBlocksKeepsBlockIDNull(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cross-block anchor", "One.\n\nTwo.\n")

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "One. Two."},
		"body":   "This crosses paragraphs.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		Anchor struct {
			BlockID *string `json:"block_id"`
		} `json:"anchor"`
	}](t, created)
	if comment.Anchor.BlockID != nil {
		t.Fatalf("cross-block anchor block_id = %q, want null", *comment.Anchor.BlockID)
	}
}
