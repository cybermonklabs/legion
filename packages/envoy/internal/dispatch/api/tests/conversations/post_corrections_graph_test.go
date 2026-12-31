//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func graphBody(t *testing.T, handler http.Handler, query url.Values) map[string]any {
	t.Helper()
	response := apitest.GraphRequest(t, handler, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?%s: status=%d body=%s", query.Encode(), response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]any](t, response)
}

func deletedMarkOf(node map[string]any) (at any, ok bool) {
	at, present := node["deleted_at"]
	return at, present && at != nil
}

func TestTheGraphNodeOfADeletedPostSaysItIsDeleted(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	root := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A root comment whose edge row a reader meets.")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "A reply under that root.", "reply_to": root.ID,
	}, "alice")

	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + reply.ID}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Excerpt == nil ||
		outgoing.Edges[0].Excerpt.Text != "A root comment whose edge row a reader meets." {
		t.Fatalf("the reply's edges before the delete = %#v, want one replies_to carrying the root's text", outgoing.Edges)
	}
	if node := graphBody(t, handler, url.Values{"to": {"dispatch://" + issue.Key + "/comment/" + root.ID}}); func() bool {
		target, _ := node["node"].(map[string]any)
		_, marked := deletedMarkOf(target)
		return marked
	}() {
		t.Fatalf("the root's node carries a delete mark before anyone deleted it: %#v", node["node"])
	}

	apitest.DeleteThreadComment(t, handler, root.ID, "alice")

	named := graphBody(t, handler, url.Values{"to": {"dispatch://" + issue.Key + "/comment/" + root.ID}})
	target, _ := named["node"].(map[string]any)
	if _, marked := deletedMarkOf(target); !marked {
		t.Fatalf("the deleted comment's own graph node = %#v, want the delete mark every other read of it carries", target)
	}

	edges := graphBody(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + reply.ID}})
	rows, _ := edges["edges"].([]any)
	if len(rows) != 1 {
		t.Fatalf("the reply's edges after the delete = %#v, want the one replies_to row", edges["edges"])
	}
	row, _ := rows[0].(map[string]any)
	other, _ := row["node"].(map[string]any)
	if _, marked := deletedMarkOf(other); !marked {
		t.Fatalf("the edge row naming the deleted comment = %#v, want the delete mark and no excerpt", row)
	}
}
