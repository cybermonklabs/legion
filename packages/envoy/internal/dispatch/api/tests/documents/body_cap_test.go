//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestACommentIsBoundedBlockByBlockRatherThanAsAWhole(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BLK", "Block bounds", "before")

	long := apitest.ParagraphBody(6, 20_000)
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": long}, "alice")
	if comment.Body != long {
		t.Fatalf("the comment written back is %d units, want the %d sent", text.Units16(comment.Body), text.Units16(long))
	}
	listed := apitest.DecodeBody[displaymodel.ItemBlocks](t, apitest.DispatchRequest(t, handler,
		http.MethodGet, "/api/v1/comments/"+comment.ID+"/blocks", nil, "alice"))
	if !listed.Indexed || len(listed.Blocks) != 6 {
		t.Fatalf("a comment of six 20,000-unit paragraphs lists %d blocks (indexed=%v), want six", len(listed.Blocks), listed.Indexed)
	}

	before := apitest.CountCommentRows(t, handler, issue.Key)
	overInBlockTwo := strings.Repeat("a", 10) + "\n\n" + strings.Repeat("b", contracts.DispatchBlockUnits+1)
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": overInBlockTwo}, "alice")
	testserver.AssertBlockCapExceeded(t, "a second paragraph one unit over", refused, "body", 2, "paragraph", contracts.DispatchBlockUnits+1)
	if after := apitest.CountCommentRows(t, handler, issue.Key); after != before {
		t.Fatalf("the issue holds %d comments after the refusal, want the %d it held", after, before)
	}
}

func TestBodiesAreBoundedOnEveryWriteRoute(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "CAP", "Body bounds", "before")
	edited := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "before the edit"}, "alice")
	accepted := apitest.ParagraphBody(2, 20_000)
	overCap := apitest.OverCapCases(contracts.DispatchBlockUnits)
	tooManyBlocks := apitest.ParagraphBody(contracts.DispatchItemBlocks+1, 1)

	for name, route := range map[string]struct {
		accepted int
		send     func(body string) *httptest.ResponseRecorder
		settle   func(t *testing.T, accepted *httptest.ResponseRecorder)
	}{
		"comment create": {accepted: http.StatusCreated, send: func(body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": body}, "alice")
		}},
		"comment edit": {accepted: http.StatusOK, send: func(body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+edited.ID, map[string]any{"body": body}, "alice")
		}},
		"message create": {accepted: http.StatusCreated, send: func(body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": body}, "alice")
		}},
		"broadcast create": {accepted: http.StatusCreated, send: func(body string) *httptest.ResponseRecorder {
			return apitest.PostBroadcast(t, handler, map[string]any{
				"body": body, "delivery": "btw", "session_ids": []string{"planner"},
			}, "alice")
		}, settle: func(t *testing.T, accepted *httptest.ResponseRecorder) {
			testserver.AwaitBroadcastDeliveries(t, handler, apitest.DecodeBody[apitest.BroadcastResponse](t, accepted).ID)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			sent := route.send(accepted)
			if sent.Code != route.accepted {
				t.Fatalf("a body of two 20,000-unit paragraphs: status=%d body=%.300s, want %d", sent.Code, sent.Body.String(), route.accepted)
			}
			written := apitest.DecodeBody[struct {
				Body string `json:"body"`
			}](t, sent).Body
			if written != accepted {
				t.Fatalf("the body written back is %d units, want the %d sent", text.Units16(written), text.Units16(accepted))
			}
			if route.settle != nil {
				route.settle(t, sent)
			}
			for caseName, test := range overCap {
				t.Run(caseName, func(t *testing.T) {
					testserver.AssertBlockCapExceeded(t, name, route.send(test.Text), "body", 1, "paragraph", test.Length)
				})
			}
			t.Run("one block over the count", func(t *testing.T) {
				assertBlockCountExceeded(t, name, route.send(tooManyBlocks), "body", contracts.DispatchItemBlocks+1)
			})
		})
	}
}
