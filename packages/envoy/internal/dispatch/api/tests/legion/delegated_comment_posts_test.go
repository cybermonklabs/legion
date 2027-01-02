//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestADelegatedTokenPostsTheSameAtOneAddress sends what a delegated token may write, and what it may not, to POST /api/v2/comments:
// a refusal has the code of the older address, writes nothing, and leaves the key that all of them carry to the next one.
func TestADelegatedTokenPostsTheSameAtOneAddress(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated comments")
	other := testserver.SeedProject(t, rig.BrokerTokenRig, "VAULT", "Comments that the token does not cover")
	const address = "/api/v2/comments"

	for _, body := range []map[string]any{
		{"issue": own.Issue, "body": "A text of an issue."},
		{"reply_to": own.Comment, "body": "An answer."},
		{"artifact": own.Document, "body": "A text of a document."},
	} {
		operation := apitest.DelegationOperation{Name: body["body"].(string), Method: http.MethodPost, Path: address, Kind: "comment", Event: "comment.created"}
		rig.RequireRecordedOperation(t, operation, rig.Send(t, operation.Method, operation.Path, body, ""))
	}

	before := delegationEffectSnapshot(t, rig)
	issue, otherIssue := "/api/v2/issues/"+own.Issue+"/comments", "/api/v2/issues/"+other.Issue+"/comments"
	toAnAgent := map[string]any{"mentions": []any{map[string]any{"target": "session:s-2"}}}
	for _, row := range []struct {
		what, older           string
		olderMembers, members map[string]any
	}{
		{"a text to an agent", "/api/v2/agents/s-2/comments", nil, map[string]any{"agent": "s-2"}},
		{"a text that an agent gets", issue, toAnAgent, map[string]any{"issue": own.Issue, "mentions": toAnAgent["mentions"]}},
		{"an answer to a comment of another project", otherIssue, map[string]any{"reply_to": other.Comment}, map[string]any{"reply_to": other.Comment}},
		{"a text of an issue of another project", otherIssue, nil, map[string]any{"issue": other.Issue}},
		{"a text of a document of another project", "/api/v2/artifacts/" + other.Document + "/comments", nil, map[string]any{"artifact": other.Document}},
	} {
		post := func(path string, members map[string]any) (int, string) {
			body := map[string]any{"body": "Not for this token."}
			maps.Copy(body, members)
			answer := rig.Send(t, http.MethodPost, path, body, "one-key")
			return answer.Code, apitest.RefusalCode(answer.Body.Bytes())
		}
		wantStatus, want := post(row.older, row.olderMembers)
		status, code := post(address, row.members)
		if status != http.StatusForbidden || wantStatus != status || code != want {
			t.Errorf("%s: %d %s, want the 403 of the older address, %d %s", row.what, status, code, wantStatus, want)
		}
	}
	delegationUnchanged(t, rig, before, "the refused texts")
	allowed := apitest.DelegationOperation{Name: "a text under the key of the refused ones", Method: http.MethodPost, Path: address, Kind: "comment", Event: "comment.created"}
	rig.RequireRecordedOperation(t, allowed, rig.Send(t, allowed.Method, allowed.Path, map[string]any{"issue": own.Issue, "body": "For this token."}, "one-key"))
}
