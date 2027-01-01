//go:build testhooks

package documents_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestAnchoredCommentOfManyBlocksReachesTheMarginWhole(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchored body bounds", "The quick brown fox")
	body := apitest.ParagraphBody(6, 20_000)

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":   body,
		"anchor": map[string]any{"artifact": "spec", "quote": "quick brown fox"},
	}, "alice")
	if comment.Body != body {
		t.Fatalf("the comment written back is %d units, want the %d sent", text.Units16(comment.Body), text.Units16(body))
	}

	projection := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID)
	margin, ok := projection["text"].(string)
	if !ok {
		t.Fatalf("the margin record of the anchored comment = %#v, want its text", projection)
	}
	if margin != body {
		t.Fatalf("the margin record holds %d UTF-16 units, want the body of %d sent whole; a margin holding a summary instead would spend less of its 256 KiB record budget than the bounds allow",
			text.Units16(margin), text.Units16(body))
	}
}
