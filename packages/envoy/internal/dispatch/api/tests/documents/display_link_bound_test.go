//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestACommentListAnswersWithOneBodyPastTheLinkBoundAsItsText(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "LBND", "Comments with links", "# Spec\n")
	address := "/" + strings.Repeat("a", contracts.DispatchBlockUnits-len("[r]: /"))
	past := strings.Repeat("[x][r] ", pmdoc.MaxDisplayLinkBytes/len(address)+1) + "\n\n[r]: " + address
	const before, after = "See [one](/first).", "See [two](/last)."
	for _, body := range []string{before, past, after} {
		if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": body}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create a comment of %d bytes: status=%d body=%.300s", len(body), created.Code, created.Body.String())
		}
	}
	answer := apitest.TreesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/comments", true)
	var comments []struct {
		Body string          `json:"body"`
		Tree json.RawMessage `json:"body_tree"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &comments); answer.Code != http.StatusOK || err != nil || len(comments) != 3 {
		t.Fatalf("the list answers status %d with %d comments: %v", answer.Code, len(comments), err)
	}
	for _, comment := range comments {
		held := apitest.TreeStrings(t, comment.Tree)
		switch comment.Body {
		case before, after:
			if want := strings.TrimSuffix(comment.Body[strings.Index(comment.Body, "(")+1:], ")."); !slices.Contains(held, want) {
				t.Errorf("%q is drawn as %s, want a link to %s", comment.Body, comment.Tree, want)
			}
		case past:
			if !slices.Contains(held, "[r]: "+address) || slices.Contains(held, address) || len(comment.Tree) > 2*len(past) {
				t.Errorf("the comment past the bound has %d bytes and a tree of %d, want its text as written", len(past), len(comment.Tree))
			}
		default:
			t.Errorf("the list holds a comment of %d bytes that nobody wrote", len(comment.Body))
		}
	}
}
