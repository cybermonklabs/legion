//go:build testhooks

package rest_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type requestThatNeedsAMember struct {
	route   string
	class   string
	values  core.StepPathForTest
	body    map[string]any
	needs   map[string]string
	refused string
}

func TestAWriteRefusesARequestWithoutAMemberItNeeds(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "asks", "comments", "documents", "messages", "records")
	t.Parallel()
	rig, session := newHiddenPairRig(t, fixture, "person-broker")
	for _, drive := range requestsThatNeedAMember(t, rig) {
		method, pattern, _ := strings.Cut(drive.route, " ")
		path := pattern
		for name, value := range drive.values {
			path = strings.ReplaceAll(path, "{"+name+"}", value)
		}
		class := session
		if drive.class != "" {
			class = rig.Class(t, drive.class)
		}
		whole, err := json.Marshal(drive.body)
		if err != nil {
			t.Fatal(err)
		}
		send := func(body json.RawMessage) apitest.CallResult {
			return rig.SendCall(t, class, method, pattern, path, body)
		}
		var refusal string
		if drive.refused != "" {
			call := send(whole)
			apitest.RequireCall(t, drive.route+" with each member", call, apitest.CallRefused(drive.refused))
			refusal = call.Body
		}
		for member, code := range drive.needs {
			t.Run(drive.route+"/"+member, func(t *testing.T) {
				call := send(apitest.WithoutMembers(t, whole, strings.Fields(member)))
				apitest.RequireCall(t, "the call without "+member, call, apitest.CallRefused(code))
				if call.Body == refusal {
					t.Errorf("the call without %s answered %d %s as the call with it does", member, call.Status, call.Body)
				}
			})
		}
	}
}

func requestsThatNeedAMember(t *testing.T, rig testserver.WriteRig) []requestThatNeedsAMember {
	t.Helper()
	read := func(sql string) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	issue := core.StepPathForTest{"key": apitest.WriteIssueTitled}
	ask := core.StepPathForTest{"id": read(matrixAskBy(matrixAskReword)["ask"])}
	recorded := core.StepPathForTest{"key": matrixUnlinked(matrixUnlinkedChecks)}
	upload := map[string]any{"name": "left-out.md", "content": ""}
	return []requestThatNeedsAMember{
		{route: "PATCH /api/v2/asks/{id}", values: ask, body: map[string]any{"question": "Which one, then?"}, needs: map[string]string{"question": "INVALID_ASK"}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, needs: map[string]string{"expected_edited_at": "ASK_REVISION_REQUIRED"},
			body: map[string]any{"state": "answered", "text": "This one.", "expected_edited_at": nil}},
		{route: "POST /api/v2/artifacts/{id}/plan-reviews", values: core.StepPathForTest{"id": read(matrixDocument(matrixPlan)["artifact"])},
			body: map[string]any{"version": 1}, needs: map[string]string{"version": "INVALID_REVIEW"}},
		{route: "POST /api/v2/issues", body: map[string]any{"project": apitest.BrokerTestProject, "title": "Left out", "force": true},
			needs: map[string]string{"project": "INVALID_ISSUE", "title": "INVALID_ISSUE"}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, body: map[string]any{"status": "in_progress", "include_children": true},
			needs: map[string]string{"status": "STATUS_CHANGE_INPUT"}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, needs: map[string]string{"advances_revision": "ADVANCES_REVISION"}, refused: "ADVANCES_INPUT",
			body: map[string]any{"advances": []any{writeMissingID, apitest.WriteCommentPrivate}, "advances_revision": 0}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, needs: map[string]string{"expected_sequence": "STATUS_WRITE_INPUT"}, refused: "STATUS_WRITE_NOT_PERMITTED",
			body: map[string]any{"check_admission": true, "expected_sequence": json.Number(read(`select last_seq::text from issues where key = '` + apitest.WriteIssueTitled + `'`))}},
		{route: "POST /api/v2/issues/{key}/close", class: "browser", values: issue, needs: map[string]string{"request_id": "CLOSE_INPUT", "expected_revision": "CLOSE_INPUT"},
			body: map[string]any{"request_id": "01234567-0000-4000-8000-0000000000c1",
				"expected_revision": json.Number(read(`select last_seq::text from issues where key = '` + apitest.WriteIssueTitled + `'`))}},
		{route: "POST /api/v2/issues", needs: map[string]string{"components.reason": "COMPONENTS_INPUT"},
			body: map[string]any{"project": apitest.BrokerTestProject, "title": "Left out", "force": true,
				"components": map[string]any{"mode": "none", "reason": "A chore."}}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, needs: map[string]string{"components.ids": "COMPONENTS_INPUT"}, refused: "COMPONENTS_INPUT",
			body: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []any{"left-out-no-such-component"}}}},
		{route: "POST /api/v2/issues/{key}/comments", values: core.StepPathForTest{"key": matrixCommentsIssue(matrixAnchorIssue)}, needs: map[string]string{"anchor.quote": "INVALID_ANCHOR"},
			body: map[string]any{"body": "A comment.", "anchor": map[string]any{"artifact": read(matrixIssueDocumentID), "quote": matrixPendingQuote}}},
		{route: "POST /api/v2/artifacts/{id}/edits", values: core.StepPathForTest{"id": read(matrixDocument(matrixEdited)["artifact"])},
			needs: map[string]string{"ops.*.with": "REPLACE_FIELDS", "precondition.document": "INVALID_PRECONDITION"},
			body: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "with": "beta"}},
				"precondition": map[string]any{"document": matrixStaleToken}}},
		{route: "POST /api/v2/agents/{session_id}/messages", values: core.StepPathForTest{"session_id": apitest.UnreadableRowRecipient},
			body: map[string]any{"body": "A message.", "delivery": "btw"}, needs: map[string]string{"delivery": "MESSAGE_INPUT"}},
		{route: "POST /api/v2/messages/{id}/replies", values: core.StepPathForTest{"id": matrixMessageID(matrixTargetedIssueMessage)},
			body: map[string]any{"attempt": 1, "body": "A reply."}, needs: map[string]string{"attempt": "REPLY_FORBIDDEN"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, needs: map[string]string{"check": "RESULT_INPUT", "commit": "RESULT_INPUT", "verdict": "RESULT_INPUT"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "fail"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, needs: map[string]string{"negative_control": "NEGATIVE_CONTROL_REQUIRED"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "pass", "negative_control": "The rule removed."}},
		{route: "POST /api/v2/issues/{key}/result-carries", values: core.StepPathForTest{"key": matrixRecord(matrixCarryResults)},
			needs: map[string]string{"check": "RESULT_INPUT", "commit": "RESULT_INPUT", "carried_from": "RESULT_INPUT", "reason": "RESULT_INPUT"},
			body:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}},
		{route: "POST /api/v2/deploys", body: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
			needs: map[string]string{"repo": "DEPLOY_INPUT", "program": "DEPLOY_INPUT", "commit": "DEPLOY_INPUT"}},
		{route: "POST /api/v2/projects", body: map[string]any{"key": "LEFTOUT", "name": "Left out"}, needs: map[string]string{"key": "INVALID_PROJECT"}},
		{route: "POST /api/v2/projects", class: "shared-agent", needs: map[string]string{"default_assignee": "INVALID_PROJECT"},
			body: map[string]any{"key": "LEFTOWNER", "name": "Left out", "default_assignee": matrixRecordsAssignee,
				"actor": map[string]any{"kind": "session", "id": apitest.WriteActingSession}}},
		{route: "POST /api/v2/issues/{key}/handoffs", values: issue, body: map[string]any{"phase": "implement", "body": `{"note":"done"}`},
			needs: map[string]string{"phase": "HANDOFF_INPUT"}},
		{route: "POST /api/v2/issues/{key}/lenses", values: core.StepPathForTest{"key": matrixRecord(matrixLenses)},
			body: map[string]any{"on": matrixLensSpec, "kind": "trade-off"}, needs: map[string]string{"on": "LENS_INPUT", "kind": "LENS_KIND_REQUIRED"}},
		{route: "POST /api/v2/issues/{key}/artifacts", values: issue, body: upload, needs: map[string]string{"name": "INVALID_ARTIFACT"}},
		{route: "POST /api/v2/projects/{key}/artifacts", values: core.StepPathForTest{"key": apitest.BrokerTestProject}, body: upload, needs: map[string]string{"name": "INVALID_ARTIFACT"}},
	}
}
