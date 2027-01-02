package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// If this test fails because it is brittle, delete it.
func TestAnApprovedVersionHoldingARepeatedBlockIDCarriesNothing(t *testing.T) {
	t.Parallel()
	database, service, artifactID := seededRegionDocument(t)
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	editLiveTree(t, service, artifactID, appendSecondRegionAsk(t))
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		_, err := service.NamedVersion(ctx, artifactID, "Named by the agent with the repeat", agent)
		return err
	})
	repeated := latestVersionNumber(t, service, artifactID)
	if markdown := storedVersionMarkdown(t, database, artifactID, repeated); strings.Count(markdown, "#region") != 2 {
		t.Fatalf("version %d = %q, want it to hold the block id twice", repeated, markdown)
	}
	approveStoredVersion(t, database, artifactID, repeated, "alice")

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		kept := tree.Children[:0]
		seen := false
		for _, child := range tree.Children {
			if child.Type == "ask" && child.ID() == "region" {
				if seen {
					continue
				}
				seen = true
			}
			kept = append(kept, child)
		}
		tree.Children = kept
		return tree
	})
	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		_, err := service.NamedVersion(ctx, artifactID, "Named by the agent without the repeat", agent)
		return err
	})
	named := latestVersionNumber(t, service, artifactID)
	if markdown := storedVersionMarkdown(t, database, artifactID, named); named != repeated+1 || strings.Count(markdown, "#region") != 1 {
		t.Fatalf("version %d = %q, want version %d holding the block once", named, markdown, repeated+1)
	}
	if text := asAgentReadsIt(t, service, artifactID); !strings.Contains(text, `#region state="answered" answered_by="alice" `) {
		t.Fatalf("the document reads\n%s\nwant the question answered by alice, who approved", text)
	}
	if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
		t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version %d alone and no event", reviews, approvals, repeated)
	}
}
