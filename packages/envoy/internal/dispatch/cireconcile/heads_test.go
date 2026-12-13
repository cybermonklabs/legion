package cireconcile

import (
	"encoding/json"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Each field the observation keeps of a commit status GitHub's REST answer lists (context, state,
// created_at, target_url, description) reaches its own field, and a null link and description map
// as empty.
func TestAListedCommitStatusMapsEachFieldAndANullLinkAndDescriptionAsEmpty(t *testing.T) {
	t.Parallel()
	const sha = "89abcdef0123456789abcdef0123456789abcdef"
	var statuses []github.RepoStatus
	if err := json.Unmarshal([]byte(`[
		{
			"id": 4021,
			"context": "ci/preview",
			"state": "failure",
			"created_at": "2026-11-17T05:00:00Z",
			"updated_at": "2026-11-17T05:01:00Z",
			"target_url": "https://ci.example.com/acme/widgets/4021",
			"description": "The preview build failed"
		},
		{
			"id": 4022,
			"context": "ci/lint",
			"state": "success",
			"created_at": "2026-11-17T05:02:00Z",
			"target_url": null,
			"description": null
		}
	]`), &statuses); err != nil {
		t.Fatalf("decode the listed statuses: %v", err)
	}
	want := []contracts.StatusObservation{
		{
			Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
			Context: "ci/preview", State: "failure", CreatedAt: "2026-11-17T05:00:00Z",
			URL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build failed",
		},
		{
			Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
			Context: "ci/lint", State: "success", CreatedAt: "2026-11-17T05:02:00Z",
			URL: "", Description: "",
		},
	}
	if len(statuses) != len(want) {
		t.Fatalf("decoded %d statuses, want %d", len(statuses), len(want))
	}
	for i := range statuses {
		got, ok := githubRepoStatusObservation(&statuses[i], "acme", "widgets", "7", sha)
		if !ok || got != want[i] {
			t.Errorf("status %d (%s): got %+v, ok %v\nwant %+v, ok true", statuses[i].GetID(), statuses[i].GetContext(), got, ok, want[i])
		}
	}
}
