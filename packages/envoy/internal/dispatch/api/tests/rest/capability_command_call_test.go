//go:build testhooks

package rest_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// commandRequest is a request as packages/envoy-client's dispatch command sends it, written out by
// hand: a planner that built both the check's step and its call would make one mistake twice.
type commandRequest struct {
	method, path string
	body         map[string]any
	file         *commandFile
}

type commandFile struct {
	fields      map[string]string
	contentType string
	content     string
}

func (sent commandRequest) Serve(t *testing.T, twin *testserver.BrokerTokenRig, class apitest.CredentialClass) apitest.CallResult {
	t.Helper()
	body := any(sent.body)
	if actor := class.Actor(); actor != nil && sent.file == nil {
		body = mergeMap(sent.body, map[string]any{"actor": actor})
	}
	if sent.file != nil {
		body = nil
	}
	request := class.Request(t, sent.method, sent.path, body)
	if sent.file != nil {
		form, formType, err := apitest.MultipartUpload(sent.file.fields, sent.file.fields["name"], sent.file.contentType, []byte(sent.file.content))
		if err != nil {
			t.Fatal(err)
		}
		request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(form.Bytes())), int64(form.Len())
		request.Header.Set("Content-Type", formType)
	}
	response := twin.Serve(request)
	result := apitest.CallResult{Status: response.Code, Body: response.Body.String(), Method: sent.method, Path: sent.path}
	if response.Code >= http.StatusBadRequest {
		result.Code = apitest.GateRefusalOf(response).Code
	}
	return result
}

// commandForm is a command whose argument is written in one of the forms its tool takes, and the
// request the command sends for it.
type commandForm struct {
	name, command string
	class         apitest.CredentialClass
	targets       map[string]string
	policy        map[string]any
	want          apitest.MatrixWant
	gaps          []string
	// path is the step's where it is not that of the command's call.
	path string
	sent commandRequest
}

func requireCommandFormsJudged(t *testing.T, rig testserver.CapabilityRig, forms []commandForm) {
	t.Helper()
	for _, row := range forms {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.Ask(t, row.class, row.command, row.targets, row.policy).Answer
			step := apitest.OneStep(t, row.name, answer)
			var gaps []string
			for _, gap := range answer.Gaps {
				gaps = append(gaps, gap.Reason+" "+gap.Input)
			}
			want := make([]string, len(row.gaps))
			for index, input := range row.gaps {
				want[index] = "INPUT_NOT_DECLARED " + input
			}
			if strings.Join(gaps, ", ") != strings.Join(want, ", ") {
				t.Errorf("the check names the gaps %v, want %v", gaps, want)
			}
			call := row.sent.Serve(t, rig.Call, row.class)
			if step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code || step.Input != row.want.Input {
				t.Fatalf("the check answered %+v, want %s; the command's call answered %d %s", step, row.want, call.Status, call.Body)
			}
			if path := cmp.Or(row.path, call.Path); step.Path != "" && step.Path != path {
				t.Errorf("the step names %s, want %s", step.Path, path)
			}
			apitest.RequireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}

func wantInputNotResolved(input string) apitest.MatrixWant {
	return apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: input, Status: http.StatusCreated}
}

func pictureOf(issue string) string {
	return "![shot.png](dispatch://" + issue + "/artifact/shot-png@v1)"
}

func TestACheckReadsEachFormOfAnArgumentAsTheCommandSendsIt(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "comments", "issues")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	scoped, browser := rig.Class(t, "project-scoped"), rig.Class(t, "browser")
	commented, anchors := matrixCommentsIssue(matrixCommentedIssue), matrixCommentsIssue(matrixAnchorIssue)
	ask, anchored, issueDocument := rig.RowID(t, matrixAskID), rig.RowID(t, matrixAnchoredID), rig.RowID(t, matrixIssueDocumentID)
	projectDocument := rig.RowID(t, matrixProjectDocumentID)
	escaped := strings.Replace(matrixPersonsComment, "-", "%2D", 1)
	linked := matrixIssue(matrixLinkedElsewhere)
	const link = "https://github.com/acme/matrix/issues/701"
	atTheBound := func(text string) string { return text + strings.Repeat("w", asking.MaxQuestionUnits-len(text)) }
	requireCommandFormsJudged(t, rig, []commandForm{
		{name: "an empty parent, repository and due date clear", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": apitest.CapabilityOwnP0}, policy: map[string]any{"parent": "", "repo": "", "due_date": ""},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityOwnP0, body: map[string]any{"parent": nil, "repo": nil, "due_date": nil}}},
		{name: "a comment by its link", command: "dispatch_edit_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + commented + "/comment/" + matrixBrokerSessionComment}, policy: map[string]any{"body": "Reworded by its link."},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + matrixBrokerSessionComment, body: map[string]any{"body": "Reworded by its link."}}},
		{name: "a comment of a document by its link", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixDocumentComment},
			want:    apitest.WantAllowed(),
			sent:    commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentComment + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a comment by a link two comments answer to", command: "dispatch_edit_comment", class: person,
			targets: map[string]string{"comment": "dispatch://" + apitest.CapabilityTitled + "/comment/" + apitest.CapabilityCommentPrefix}, policy: map[string]any{"body": "Which one?"},
			want: apitest.WantDenied("ID_AMBIGUOUS"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + apitest.CapabilityCommentPrefix, body: map[string]any{"body": "Which one?"}}},
		{name: "a comment by a link whose short id a document's comment shares", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + commented + "/comment/" + matrixTwinPrefix},
			want:    apitest.WantAllowed(), path: "/api/v2/comments/" + matrixTwinPrefix + "/state",
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixIssueTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a document's comment by a link whose short id an issue's comment shares", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixTwinPrefix},
			want:    apitest.WantAllowed(), path: "/api/v2/comments/" + matrixTwinPrefix + "/state",
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "an ask by a link with a short id", command: "dispatch_follow", class: scoped,
			targets: map[string]string{"ask": "dispatch://" + commented + "/ask/" + ask[:13]},
			want:    apitest.WantAllowed(), path: "/api/v2/asks/" + ask[:13] + "/followers/" + apitest.BrokerTestSession,
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/asks/" + ask + "/followers/" + apitest.BrokerTestSession, body: map[string]any{}}},
		{name: "a reply to an id of zeros beside a GitHub reference", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": "acme/matrix#9"}, policy: map[string]any{"body": "To no comment.", "reply_to": "00000000-0000-0000-0000-000000000000"},
			want: apitest.WantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + linked + "/comments",
				body: map[string]any{"body": "To no comment.", "reply_to": "00000000-0000-0000-0000-000000000000"}}},
		{name: "a reply that names only a comment of an issue", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "Where the comment is.", "reply_to": "{" + matrixPersonsComment + "}"},
			want:   apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "Where the comment is.", "reply_to": "{" + matrixPersonsComment + "}"}}},
		{name: "a reply that names only a comment of a document", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "Where the comment is.", "reply_to": matrixDocumentComment},
			want:   apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "Where the comment is.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names only a deleted comment", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "To a withdrawn comment.", "reply_to": matrixDeletedComment},
			want:   apitest.WantDenied("POST_DELETED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "To a withdrawn comment.", "reply_to": matrixDeletedComment}}},
		{name: "an issue by its GitHub reference", command: "dispatch_issue_update", class: scoped,
			targets: map[string]string{"issue": "acme/matrix#9"}, policy: map[string]any{"title": "Renamed by its GitHub reference"},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + linked, body: map[string]any{"title": "Renamed by its GitHub reference"}}},
		{name: "a reply to a passage of a comment", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On that passage.", "reply_to": "dispatch://" + anchors + "/comment/" + anchored + "#b-b1"},
			want: apitest.WantRuleAtCall("REQUEST_TOO_LARGE").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On that passage.", "reply_to": anchored, "reply_to_block": "b1"}}},
		{name: "a reply to a passage by a link that escapes its id", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented},
			policy:  map[string]any{"body": "By an escaped id.", "reply_to": "dispatch://" + commented + "/comment/" + escaped + "#b-b1"},
			want:    apitest.WantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By an escaped id.", "reply_to": escaped, "reply_to_block": "b1"}}},
		{name: "a reply that names only the link of an issue's comment", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "By a link alone.", "reply_to": "dispatch://" + commented + "/comment/" + matrixPersonsComment},
			want:   apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a link alone.", "reply_to": matrixPersonsComment}}},
		{name: "a reply that names only the link of a document's comment", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "By a link alone.", "reply_to": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixDocumentComment},
			want:   apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By a link alone.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names a document's comment by the document's file name", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "By a file name.", "reply_to": "dispatch://" + matrixComments + "/artifact/" + matrixProjectDocumentName + "/comment/" + matrixDocumentComment},
			want:   apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By a file name.", "reply_to": matrixDocumentComment}}},
		{name: "a reply by a link that names the call's own document", command: "dispatch_comment", class: person,
			targets: map[string]string{"project": matrixComments, "artifact": "matrix-notes"},
			policy:  map[string]any{"body": "By one name.", "reply_to": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixDocumentComment},
			want:    apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By one name.", "reply_to": matrixDocumentComment}}},
		{name: "a reply by a link that names the document another way than the call", command: "dispatch_comment", class: person,
			targets: map[string]string{"project": matrixComments, "artifact": projectDocument},
			policy:  map[string]any{"body": "By two names.", "reply_to": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixDocumentComment},
			want:    wantInputNotResolved("reply_to"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By two names.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names only a passage of a comment", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "On that passage.", "reply_to": "dispatch://" + anchors + "/comment/" + anchored + "#b-b1"},
			want:   apitest.WantRuleAtCall("REQUEST_TOO_LARGE").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On that passage.", "reply_to": anchored, "reply_to_block": "b1"}}},
		{name: "a reply to a comment by a short id", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "By a short id.", "reply_to": matrixTwinPrefix},
			want: wantInputNotResolved("reply_to"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a short id.", "reply_to": matrixIssueTwin}}},
		{name: "a reply to a comment by a short id without its hyphen", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "By no start.", "reply_to": strings.ReplaceAll(matrixIssueTwin, "-", "")[:12]},
			want: apitest.WantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By no start.", "reply_to": strings.ReplaceAll(matrixIssueTwin, "-", "")[:12]}}},
		{name: "a reply that names only a link with a short id", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "By a link's short id.", "reply_to": "dispatch://" + commented + "/comment/" + matrixTwinPrefix},
			want:   wantInputNotResolved("reply_to"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a link's short id.", "reply_to": matrixIssueTwin}}},
		{name: "a reply to a passage the comment lacks", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On no passage.", "reply_to": "dispatch://" + anchors + "/comment/" + anchored + "#b-b9"},
			want: apitest.WantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On no passage.", "reply_to": anchored, "reply_to_block": "b9"}}},
		{name: "a reply to a part of an ask", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "On that part.", "reply_to_ask": "dispatch://" + commented + "/ask/" + ask + "#b-b1"},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "On that part.", "ask_id": ask, "reply_to_block": "b1"}}},
		{name: "a reply to an ask by a short id", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "By a short id.", "reply_to_ask": ask[:8]},
			want: wantInputNotResolved("reply_to_ask"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a short id.", "ask_id": ask}}},
		{name: "a reply that mentions a session, to an ask whose id is in quotes", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented},
			policy:  map[string]any{"body": "By an id in quotes.", "reply_to_ask": `"` + ask + `"`, "mentions": []any{"session:" + apitest.UnreadableRowRecipient}},
			want:    apitest.WantDenied("ASK_ID_INPUT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By an id in quotes.", "ask_id": `"` + ask + `"`, "mentions": []any{map[string]any{"target": "session:" + apitest.UnreadableRowRecipient}}}}},
		{name: "a comment of a picture alone", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "", "images": []any{"shot.png"}},
			want: wantInputNotResolved("images"), gaps: []string{"images"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments", body: map[string]any{"body": pictureOf(commented)}}},
		{name: "an ask of a picture alone", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"question": "", "images": []any{"shot.png"}},
			want: wantInputNotResolved("images"), gaps: []string{"images"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": pictureOf(commented)}}},
		{name: "an ask of a reference alone", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"question": "", "ref": "dispatch://" + anchors},
			want: apitest.WantAllowed(), gaps: []string{"ref"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": "\n\nRef: dispatch://" + anchors}}},
		{name: "an ask whose question holds its reference", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"question": atTheBound("Does dispatch://" + anchors + " hold? "), "ref": "dispatch://" + anchors},
			want: apitest.WantAllowed(), gaps: []string{"ref"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Does dispatch://" + anchors + " hold? ")}}},
		{name: "an ask that the line of its reference takes past the bound", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"question": atTheBound("Which way? "), "ref": "dispatch://" + anchors},
			want: apitest.WantDenied("CAP_EXCEEDED"), gaps: []string{"ref"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Which way? ") + "\n\nRef: dispatch://" + anchors}}},
		{name: "an ask that the line of a picture takes past the bound", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"question": atTheBound("Which picture? "), "images": []any{"shot.png"}},
			want: apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "images", Status: http.StatusBadRequest}, gaps: []string{"images"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Which picture? ") + "\n\n" + pictureOf(commented)}}},
		{name: "a quote of a document by its file name", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On the heading.", "artifact": matrixAnchorDocumentName, "quote": "Matrix anchors"},
			want: apitest.WantRuleAtCall("TARGET_NOT_FOUND").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On the heading.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "an ask about a quote of a document by its file name", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": anchors},
			policy:  map[string]any{"question": "Does the heading hold?", "anchor": map[string]any{"artifact": matrixAnchorDocumentName, "quote": "Matrix anchors"}},
			want:    apitest.WantRuleAtCall("TARGET_NOT_FOUND").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/asks",
				body: map[string]any{"question": "Does the heading hold?", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on a project document by its file name", command: "dispatch_comment", class: scoped,
			targets: map[string]string{"project": matrixComments, "artifact": matrixProjectDocumentName}, policy: map[string]any{"body": "On the document."},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + rig.RowID(t, matrixProjectDocumentID) + "/comments", body: map[string]any{"body": "On the document."}}},
		{name: "a comment whose owner is in ref", command: "dispatch_comment", class: person,
			targets: map[string]string{"artifact": issueDocument},
			policy:  map[string]any{"body": "By ref.", "quote": "Matrix anchors", "ref": "dispatch://" + anchors + "/artifact/matrix-anchors"},
			want:    wantInputNotResolved("ref"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By ref.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on the project document that ref names", command: "dispatch_comment", class: person,
			policy: map[string]any{"body": "By ref alone.", "ref": "dispatch://" + matrixComments + "/artifact/matrix-notes"},
			want:   wantInputNotResolved("ref"),
			sent:   commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + rig.RowID(t, matrixProjectDocumentID) + "/comments", body: map[string]any{"body": "By ref alone."}}},
		{name: "a comment on an issue's document that names no issue", command: "dispatch_comment", class: person,
			targets: map[string]string{"artifact": issueDocument}, policy: map[string]any{"body": "By the session's issue.", "quote": "Matrix anchors"},
			want: wantInputNotResolved("issue"), path: "/api/v2/artifacts/" + issueDocument + "/comments",
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By the session's issue.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment's mentions", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "To a session.", "mentions": []any{"session:" + apitest.UnreadableRowRecipient}},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "To a session.", "mentions": []any{map[string]any{"target": "session:" + apitest.UnreadableRowRecipient}}}}},
		{name: "an issue's new link", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": apitest.CapabilityTitled}, policy: map[string]any{"external_links": []any{link, link}},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityTitled, body: map[string]any{"external_links": []any{map[string]any{"url": link}}}}},
		{name: "a link another issue holds", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": apitest.CapabilityPriorityTwo}, policy: map[string]any{"external_links": []any{"https://github.com/Acme/Matrix/pull/9"}},
			want: apitest.WantDenied("EXTERNAL_LINK_TAKEN"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityPriorityTwo,
				body: map[string]any{"external_links": []any{map[string]any{"url": "https://github.com/Acme/Matrix/pull/9"}}}}},
		{name: "a close beside a new link", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": apitest.CapabilityKeyedPriority}, policy: map[string]any{"external_links": []any{link + "2"}, "status": "done"},
			want: apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "external_links", Status: http.StatusOK},
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityKeyedPriority,
				body: map[string]any{"external_links": []any{map[string]any{"url": link + "2"}}, "status": "done"}}},
		{name: "an issue's links taken away", command: "dispatch_issue_update", class: browser,
			targets: map[string]string{"issue": apitest.CapabilityControlled}, policy: map[string]any{"external_links": []any{}},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityControlled, body: map[string]any{"external_links": []any{}}}},
	})
}

func TestACheckReadsEachFormOfAnArgumentAsTheCommandSendsItOfAMessage(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	posted, message := matrixMessagedKey(matrixMessagedIssue), matrixMessageID(matrixRootMessage)
	requireCommandFormsJudged(t, rig, []commandForm{
		{name: "a message in reply to a link", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "By its link.", "in_reply_to": "dispatch://" + posted + "/message/" + message},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "By its link.", "in_reply_to": message}}},
		{name: "a message in reply to an id in another spelling", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "By a URN.", "in_reply_to": "urn:uuid:" + strings.ToUpper(message)},
			want: apitest.WantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "By a URN.", "in_reply_to": message}}},
		{name: "a message in reply to a passage whose id a full stop ends", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "On no passage.", "in_reply_to": "dispatch://" + posted + "/message/" + message + "#b-b1."},
			want: apitest.WantDenied("INVALID_MESSAGE"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On no passage.", "in_reply_to": message, "in_reply_to_block": "b1."}}},
		{name: "a message of a picture alone", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": " ", "images": []any{"shot.png"}},
			want: wantInputNotResolved("images"), gaps: []string{"images"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages", body: map[string]any{"body": pictureOf(posted)}}},
		{name: "a message in reply to a link that names no issue of its own", command: "dispatch_message", class: person,
			policy: map[string]any{"body": "On the session's issue.", "in_reply_to": "dispatch://" + posted + "/message/" + message},
			want:   wantInputNotResolved("issue"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On the session's issue.", "in_reply_to": message}}},
		{name: "a message in reply to a passage the message lacks", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "On no passage.", "in_reply_to": "dispatch://" + posted + "/message/" + message + "#b-b9"},
			want: apitest.WantDenied("INVALID_MESSAGE"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On no passage.", "in_reply_to": message, "in_reply_to_block": "b9"}}},
	})
}

func TestACheckReadsEachFormOfAnArgumentAsTheCommandSendsItOfAnUpload(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "uploads")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	uploaded := matrixUpload(matrixUploadOverAFile)
	proveCapabilitySessions(t, rig)
	personal := rig.Class(t, "writing-personal")
	otherActor, err := json.Marshal(apitest.NamedSession(apitest.SessionPersonOtherSession))
	if err != nil {
		t.Fatal(err)
	}
	requireCommandFormsJudged(t, rig, []commandForm{
		{name: "a file over a file", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": uploaded}, policy: map[string]any{"name": matrixUploadedFile, "path": "./" + matrixUploadedFile, "force": true},
			want: apitest.WantRuleAtCall("ARTIFACT_KIND_MISMATCH").Created(), gaps: []string{"force"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + uploaded + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixUploadedFile}, contentType: "text/plain", content: "The next version of the file.\n"}}},
		{name: "a file under a new name", command: "dispatch_artifact", class: person,
			targets: map[string]string{"project": matrixUploads}, policy: map[string]any{"name": "matrix-new-file.txt", "path": "matrix-new-file.txt", "summary": "A first version."},
			want: apitest.WantRuleAtCall("REQUEST_TOO_LARGE").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/projects/" + matrixUploads + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "matrix-new-file.txt", "summary": "A first version."}, contentType: "text/plain", content: "A new file.\n"}}},
		{name: "a file of an issue's plan", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadRoleName)}, policy: map[string]any{"name": "plan.md", "path": "plan.md"},
			want: apitest.WantRuleAtCall("ARTIFACT_ROLE_NAME").Created(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadRoleName) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "plan.md"}, contentType: "text/markdown", content: "# Plan\n\nThe first step.\n"}}},
		{name: "a file on a closed issue", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadClosed)}, policy: map[string]any{"name": "late.txt", "path": "late.txt"},
			want: apitest.WantDenied("ISSUE_CLOSED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadClosed) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "late.txt"}, contentType: "text/plain", content: "Too late.\n"}}},
		{name: "a file under a deleted document's name", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadDeleted)}, policy: map[string]any{"name": matrixDeletedDocument, "path": matrixDeletedDocument},
			want: apitest.WantDenied("ARTIFACT_DELETED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadDeleted) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixDeletedDocument}, contentType: "text/markdown", content: "# Back\n"}}},
		{name: "a file beside content before a foreign actor", command: "dispatch_artifact", class: personal,
			targets: map[string]string{"issue": uploaded},
			policy:  map[string]any{"name": "shape.txt", "path": "shape.txt", "content": "Inline text.", "actor": apitest.NamedSession(apitest.SessionPersonOtherSession)},
			want:    apitest.WantDenied("ARTIFACT_INPUT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + uploaded + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "shape.txt", "content": "Inline text.", "actor": string(otherActor)},
					contentType: "text/plain", content: "File text.\n"}}},
		{name: "an upload that names no owner", command: "dispatch_artifact", class: person,
			policy: map[string]any{"name": "matrix-unowned.md", "content": "# Unowned\n"},
			want:   wantInputNotResolved("issue"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadEmpty) + "/artifacts",
				body: map[string]any{"name": "matrix-unowned.md", "content": "# Unowned\n"}}},
	})
}

func TestACheckReadsEachFormOfAnArgumentAsTheCommandSendsItOfAnEditOrAResult(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "documents", "records")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	scoped, reader, edited := rig.Class(t, "project-scoped"), rig.Class(t, "read-only-broker"), rig.RowID(t, matrixDocument(matrixEdited)["artifact"])
	requireCommandFormsJudged(t, rig, []commandForm{
		{name: "a document edit by a name with no owner", command: "dispatch_doc_edit", class: scoped,
			targets: map[string]string{"artifact": matrixEdited}, policy: map[string]any{"ops": matrixEditOps},
			want: apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "artifact", Status: http.StatusOK},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit by a name with no owner, by a reader", command: "dispatch_doc_edit", class: reader,
			targets: map[string]string{"artifact": matrixEdited}, policy: map[string]any{"ops": matrixEditOps},
			want: apitest.WantDenied("READ_ONLY_TOKEN"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit whose document is in ref", command: "dispatch_doc_edit", class: person,
			targets: map[string]string{"issue": matrixDocumentIssue(matrixDocumentsOpen)},
			policy:  map[string]any{"ops": matrixEditOps, "ref": "dispatch://" + matrixDocumentIssue(matrixDocumentsOpen) + "/artifact/edited-md"},
			want:    apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "ref", Status: http.StatusOK},
			sent:    commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a result's role", command: "dispatch_result", class: person,
			targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
			policy:  map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "fail", "role": "No Role Of This Shape"},
			want:    apitest.WantAllowed(), gaps: []string{"role"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUnlinked(matrixUnlinkedChecks) + "/results",
				body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "fail"}}},
	})
}

// documentForms are the ways a call names one document, its id first.
type documentForms struct {
	name    string
	command string
	owner   map[string]string
	id      string
	named   map[string]string
	policy  map[string]any
}

func TestADocumentIsNamedByItsIDInOneSpellingAlone(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	browser, open := rig.Class(t, "browser"), matrixDocumentIssue(matrixDocumentsOpen)
	edited := rig.RowID(t, matrixDocument(matrixEdited)["artifact"])
	edit := func(document string) apitest.CapabilityStepForTest {
		t.Helper()
		return apitest.OneStep(t, "an edit of "+document, rig.Ask(t, person, "dispatch_doc_edit",
			map[string]string{"issue": open, "artifact": document}, map[string]any{"ops": matrixEditOps}).Answer)
	}
	digits := strings.ReplaceAll(edited, "-", "")
	for _, spelling := range []string{digits, strings.ToUpper(edited), "{" + edited + "}", "urn:uuid:" + edited} {
		if step := edit(spelling); step.Reason != "TARGET_NOT_READABLE" || step.Path != "" {
			t.Errorf("a document named %q, which no document is, answered %+v", spelling, step)
		}
	}
	response := rig.Check.Serve(browser.Request(t, http.MethodPost, "/api/v1/issues/"+open+"/artifacts",
		map[string]any{"name": digits, "content": "Named with the digits of another document's id."}))
	apitest.RequireTaken(t, "name a document "+digits, response, http.StatusCreated)
	named := apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact.ID
	if byName, byID := edit(digits), edit(named); byName != byID || !strings.Contains(byName.Path, named) {
		t.Errorf("the document named %q answered %+v by its name, and %+v by its id %s", digits, byName, byID, named)
	}
}

func TestACommentOfADelegatedTokenOnAnIssuesDocumentIsDecidedOnItsIssue(t *testing.T) {
	t.Parallel()
	rig, delegated := newHiddenPairRig(t, capabilityMatrixFixture(t), "delegated")
	rig.Call = rig.Check
	const quoted = "Words that a delegated token quotes."
	response := rig.Check.Serve(rig.Class(t, "browser").Request(t, http.MethodPost, "/api/v1/issues/"+apitest.CapabilityTitled+"/artifacts",
		map[string]any{"name": "delegated.md", "content": "# Delegated\n\n" + quoted + "\n"}))
	apitest.RequireTaken(t, "write the issue's document", response, http.StatusCreated)
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact.ID
	const name = "a delegated comment that names no issue"
	want := apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "issue", Status: http.StatusCreated}
	step := apitest.OneStep(t, name, rig.Ask(t, delegated, "dispatch_comment", map[string]string{"artifact": document},
		map[string]any{"body": "On those words.", "quote": quoted}).Answer)
	if step.Verdict != want.Verdict || step.Reason != want.Reason || step.Input != want.Input {
		t.Errorf("the check answered %+v, want %s", step, want)
	}
	call := commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + apitest.CapabilityTitled + "/comments",
		body: map[string]any{"body": "On those words.", "anchor": map[string]any{"artifact": document, "quote": quoted}}}.Serve(t, rig.Call, delegated)
	apitest.RequireStepAsCall(t, name, step, call, want)
}

func TestACloseBesideNewLinksUnderADoneParentIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}})
	person := rig.Class(t, "person-broker")
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.RequireTaken(t, "close the parent", twin.Serve(rig.Class(t, "browser").Request(t, http.MethodPatch, "/api/v1/issues/"+apitest.CapabilityTitled,
			map[string]any{"status": "done"})), http.StatusOK)
	}
	const name, link = "a close beside a new link and a done parent", "https://github.com/acme/matrix/issues/702"
	want := apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "external_links", Status: http.StatusOK}
	step := apitest.OneStep(t, name, rig.Ask(t, person, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityPriorityTwo},
		map[string]any{"status": "done", "parent": apitest.CapabilityTitled, "external_links": []any{link}}).Answer)
	if step.Verdict != want.Verdict || step.Reason != want.Reason || step.Input != want.Input {
		t.Errorf("the check answered %+v, want %s", step, want)
	}
	call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityPriorityTwo,
		body: map[string]any{"status": "done", "parent": apitest.CapabilityTitled, "external_links": []any{map[string]any{"url": link}}}}.Serve(t, rig.Call, person)
	apitest.RequireStepAsCall(t, name, step, call, want)
}

// The words are those of replyOwnerProblem and ownerConflictProblems in packages/envoy-client.
func TestACheckOfArgumentsThatTheCommandRefusesHasItsWordsAndNoStep(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	commented, anchors, document := matrixCommentsIssue(matrixCommentedIssue), matrixCommentsIssue(matrixAnchorIssue), rig.RowID(t, matrixProjectDocumentID)
	onIssue, onDocument := "dispatch://"+anchors+"/comment/", "dispatch://"+matrixComments+"/artifact/matrix-notes/comment/"
	for _, row := range []struct {
		name, command string
		targets       map[string]string
		policy        map[string]any
		says          string
	}{
		{name: "a reply on an issue by another issue's link", command: "dispatch_comment",
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "On which?", "reply_to": onIssue + matrixPersonsComment},
			says: "issue " + commented + " and reply_to " + onIssue + matrixPersonsComment + " name two owners; --reply-to " + onIssue + matrixPersonsComment + " alone writes on " + anchors},
		{name: "a reply on an issue by a document's link to a passage", command: "dispatch_comment",
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "On which?", "reply_to": onDocument + matrixPersonsComment + "#b-b1"},
			says: "issue " + commented + " and reply_to " + onDocument + matrixPersonsComment + "#b-b1 name two owners; --reply-to " + onDocument + matrixPersonsComment + "#b-b1 alone writes on " + matrixComments + "/matrix-notes"},
		{name: "a reply on a GitHub reference by a document's link", command: "dispatch_comment",
			targets: map[string]string{"issue": "acme/matrix#9"}, policy: map[string]any{"body": "On which?", "reply_to": onDocument + matrixDocumentComment},
			says: "issue acme/matrix#9 and reply_to " + onDocument + matrixDocumentComment + " name two owners; --reply-to " + onDocument + matrixDocumentComment + " alone writes on " + matrixComments + "/matrix-notes"},
		{name: "a reply on a document by an issue's link", command: "dispatch_comment",
			targets: map[string]string{"project": matrixComments, "artifact": "matrix-notes"}, policy: map[string]any{"body": "On which?", "reply_to": onIssue + matrixDocumentComment},
			says: "project " + matrixComments + ", artifact matrix-notes and reply_to " + onIssue + matrixDocumentComment + " name two owners; --reply-to " + onIssue + matrixDocumentComment + " alone writes on " + anchors},
		{name: "a reply on a document by a link of another project", command: "dispatch_comment",
			targets: map[string]string{"project": matrixComments, "artifact": "matrix-notes"}, policy: map[string]any{"body": "On which?", "reply_to": "dispatch://CORE/artifact/matrix-notes/comment/" + matrixDocumentComment},
			says: "project " + matrixComments + ", artifact matrix-notes and reply_to dispatch://CORE/artifact/matrix-notes/comment/" + matrixDocumentComment +
				" name two owners; --reply-to dispatch://CORE/artifact/matrix-notes/comment/" + matrixDocumentComment + " alone writes on CORE/matrix-notes"},
		{name: "a comment on a document by its id alone", command: "dispatch_comment",
			targets: map[string]string{"artifact": document}, policy: map[string]any{"body": "On the document."},
			says: "dispatch comment posts on the issue unless quote anchors it in a document, so document " + document +
				" would be dropped: add --quote to comment on a passage of it, or name only the issue"},
		{name: "an ask on a document by its id alone", command: "dispatch_ask",
			targets: map[string]string{"artifact": document}, policy: map[string]any{"question": "Does the document hold?"},
			says: "dispatch ask opens the ask on the issue unless anchor quotes a document, so artifact " + document +
				` would be dropped: add --anchor-json '{"artifact":"` + document + `","quote":"<exact text>"}' to ask about a passage of it, or drop --artifact`},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.Ask(t, person, row.command, row.targets, row.policy).Answer
			if answer.Decision != "at-call" || len(answer.Steps) != 0 || len(answer.Gaps) != 1 ||
				answer.Gaps[0].Reason != "ROUTE_NOT_CHOSEN" || answer.Gaps[0].Input != "" || answer.Gaps[0].Message != row.says {
				t.Errorf("the check answered %+v, want at-call, no step and one ROUTE_NOT_CHOSEN gap that says %s", answer, row.says)
			}
		})
	}
}

func TestALinkWithAnEscapeAnywhereInItsIDStaysAsGiven(t *testing.T) {
	t.Parallel()
	const id = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13"
	for _, kind := range []string{"ask", "comment", "message"} {
		for _, whole := range []string{id, id[:8]} {
			for _, end := range []string{"", "#b-b1"} {
				if link, held := requestkit.DispatchLinkForTest("dispatch://CORE-1/" + kind + "/" + whole + end); !held || link.ID != whole {
					t.Errorf("the link of %s %s%s names %+v, %t; want its id", kind, whole, end, link, held)
				}
				for index := range len(whole) {
					escaped := fmt.Sprintf("%s%%%02x%s", whole[:index], whole[index], whole[index+1:])
					if link, held := requestkit.DispatchLinkForTest("dispatch://CORE-1/" + kind + "/" + escaped + end); held {
						t.Errorf("the link of %s %s%s reads as the id %s, and the command sends the escape", kind, escaped, end, link.ID)
					}
				}
			}
		}
	}
}

func TestAReplyNamesItsCommentByTheLinksTheCommandTakes(t *testing.T) {
	t.Parallel()
	const id = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13"
	sent := func(reply string) (string, string) {
		call := requestkit.CommandCallOfForTest("dispatch_comment", goingtools.Arguments{"reply_to": goingtools.ArgumentString(reply)})
		return requestkit.CommandCallTextForTest(&call, "reply_to"), requestkit.CommandCallTextForTest(&call, "reply_to_block")
	}
	for _, link := range []string{"CORE-1", "CORE/artifact/notes", "CORE/artifact/notes.md", "CORE/artifact/C# notes.md", "CORE/artifact/a#b#c.md"} {
		for end, want := range map[string]string{"": "", "#b-b1": "b1", "#b-q%3A1": "q:1", "#b-a#b-c": "a#b-c"} {
			reply := "dispatch://" + link + "/comment/" + id + end
			if comment, block := sent(reply); comment != id || block != want {
				t.Errorf("a reply to %s is sent to the comment %q and its block %q, want %s and %q", reply, comment, block, id, want)
			}
		}
	}
	for _, whole := range []string{"urn:uuid:" + id, strings.ToUpper(id), "{" + id + "}"} {
		if comment, _ := sent(whole); comment != id {
			t.Errorf("a reply to %s is sent to the comment %q, want %s", whole, comment, id)
		}
	}
	for _, refused := range []string{"CORE-1/ask/" + id, "CORE-1/artifact/spec/comment/" + id, "CORE/artifact/notes@v2/comment/" + id,
		"CORE/artifact/notes/comment/#b-b1",
		"CORE/artifact/C#b-1/comment/" + id, "CORE/artifact/C# notes#b-1.md/comment/" + id, "CORE-1/comment/" + id + "#b-b1@v2",
		"CORE/artifact/C# notes.md/comment/" + id + "#b-b1@v2", "CORE/artifact/C# notes.md/comment/" + id + "#b-"} {
		if comment, block := sent("dispatch://" + refused); comment != "dispatch://"+refused || block != "" {
			t.Errorf("a reply to dispatch://%s, which the command refuses, is sent to the comment %q and its block %q", refused, comment, block)
		}
	}
}

func TestAReplyToAnAskNamesAPartOfIt(t *testing.T) {
	t.Parallel()
	const id = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13"
	sent := func(reply string) (string, string) {
		call := requestkit.CommandCallOfForTest("dispatch_comment", goingtools.Arguments{"reply_to_ask": goingtools.ArgumentString(reply)})
		return requestkit.CommandCallTextForTest(&call, "reply_to_ask"), requestkit.CommandCallTextForTest(&call, "reply_to_block")
	}
	for _, link := range []string{"CORE-1", "CORE/artifact/notes", "CORE/artifact/C# notes.md"} {
		part := "dispatch://" + link + "/ask/" + id
		if ask, block := sent(part + "#b-b2"); ask != id || block != "b2" {
			t.Errorf("a reply to %s#b-b2 is sent to the ask %q and its block %q, want %s and b2", part, ask, block, id)
		}
		for _, refused := range []string{part, part + "#b-b2@v2", "dispatch://" + link + "/comment/" + id + "#b-b2"} {
			if ask, block := sent(refused); ask != refused || block != "" {
				t.Errorf("a reply to %s, which the command refuses, is sent to the ask %q and its block %q", refused, ask, block)
			}
		}
	}
}

func TestAMessageAnswersByTheLinkOfAMessageAlone(t *testing.T) {
	t.Parallel()
	const id = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13"
	sent := func(reply string) string {
		call := requestkit.CommandCallOfForTest("dispatch_message", goingtools.Arguments{"in_reply_to": goingtools.ArgumentString(reply)})
		return requestkit.CommandCallTextForTest(&call, "in_reply_to")
	}
	if message := sent("dispatch://CORE-1/message/" + id); message != id {
		t.Errorf("an answer to the link of the message %s is sent to %q", id, message)
	}
	for _, refused := range []string{"dispatch://CORE/artifact/notes/comment/" + id, "dispatch://CORE/artifact/notes/ask/" + id, "dispatch://CORE-1/comment/" + id} {
		if message := sent(refused); message != refused {
			t.Errorf("an answer to %s, which the command refuses, is sent to the message %q", refused, message)
		}
	}
}

func TestAShortIDThatSeveralAsksShareIsLeftToTheCommand(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	const prefix, alone, secret = "cafe0003", "cafe0004", "A question the answer keeps to itself"
	const linked = "dispatch://" + apitest.CapabilityTitled + "/ask/"
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		for _, ask := range []string{apitest.ChosenID(prefix, 1), apitest.ChosenID(prefix, 2), apitest.ChosenID(alone, 1)} {
			apitest.SeedAsk(t, twin.Database, apitest.CapabilityTitled, ask, secret)
		}
	}
	person, reader := rig.Class(t, "person-broker"), rig.Class(t, "read-only-broker")
	for command, policy := range map[string]map[string]any{
		"dispatch_edit_ask":    {"question": "Which way now?"},
		"dispatch_resolve_ask": {"kind": "resolved", "reason": "Settled elsewhere."},
		"dispatch_follow":      nil,
		"dispatch_unfollow":    nil,
	} {
		whole := apitest.OneStep(t, command, rig.Ask(t, person, command, map[string]string{"ask": apitest.ChosenID(alone, 1)}, policy).Answer)
		for _, written := range []string{"", linked} {
			shared := rig.Ask(t, person, command, map[string]string{"ask": written + prefix}, policy)
			step := apitest.OneStep(t, command, shared.Answer)
			if step.Verdict != "at-call" || step.Reason != "INPUT_NOT_RESOLVED" || step.Input != "ask" || step.Path != "" {
				t.Errorf("%s of %s%s, which two asks share, answered %+v, want at-call INPUT_NOT_RESOLVED naming ask", command, written, prefix, step)
			}
			if body := shared.Response.Body.String(); strings.Contains(body, prefix+"-") || strings.Contains(body, secret) {
				t.Errorf("%s of %s%s, which two asks share, tells of them: %s", command, written, prefix, body)
			}
			single := apitest.OneStep(t, command, rig.Ask(t, person, command, map[string]string{"ask": written + alone}, policy).Answer)
			if single.Reason != "" || single.Verdict != whole.Verdict || single.Code != whole.Code || single.Message != whole.Message {
				t.Errorf("%s of %s%s, which one ask has, answered %+v, and of its whole id %+v", command, written, alone, single, whole)
			}
			if step := apitest.OneStep(t, command, rig.Ask(t, reader, command, map[string]string{"ask": written + prefix}, policy).Answer); step.Code != "READ_ONLY_TOKEN" {
				t.Errorf("%s of %s%s by a read-only token answered %+v, want denied READ_ONLY_TOKEN", command, written, prefix, step)
			}
		}
	}
}

// The spellings are those that normalizeUUID of packages/envoy-client takes and refuses.
func TestAWholeIDIsReadAsTheCommandReadsIt(t *testing.T) {
	t.Parallel()
	const id, digits = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13", "5b8e4a107c3d4e2f9a610d2c4b6e8f13"
	for _, taken := range []string{id, digits, strings.ToUpper(id), "{" + id + "}", "urn:uuid:" + id, "URN:UUID:" + digits} {
		if read, whole := core.CommandUUIDForTest(taken); !whole || read != id {
			t.Errorf("%q reads as %q, %t; want %s", taken, read, whole, id)
		}
	}
	for _, refused := range []string{"", id[:13], "{" + digits + "}", "(" + id + ")", "urn:uuid:{" + id + "}", "urn:uuid:urn:uuid:" + id,
		"5b8e-4a10-7c3d-4e2f-9a61-0d2c-4b6e-8f13", id + " "} {
		if read, whole := core.CommandUUIDForTest(refused); whole {
			t.Errorf("%q reads as the whole id %s, and the command refuses it", refused, read)
		}
	}
}

func TestATargetIDIsShownInTheSpellingItsRouteReads(t *testing.T) {
	t.Parallel()
	const id, digits = "5b8e4a10-7c3d-4e2f-9a61-0d2c4b6e8f13", "5b8e4a107c3d4e2f9a610d2c4b6e8f13"
	for given, want := range map[string]string{id: id, digits: id, strings.ToUpper(id): id, "{" + id + "}": id, "urn:uuid:" + id: id,
		"urn:uuid:" + digits: "urn:uuid:" + digits, id[:13]: id[:13]} {
		for _, kind := range []string{"ask", "comment", "message"} {
			if sent := requestkit.CommandCallOfForTest("dispatch_edit_"+kind, goingtools.Arguments{kind: goingtools.ArgumentString(given)}); requestkit.CommandCallTextForTest(&sent, kind) != want {
				t.Errorf("the %s %q is sent as %q, want %s", kind, given, requestkit.CommandCallTextForTest(&sent, kind), want)
			}
		}
	}
}

// The check reads a request's links before any rule, for any caller. The ratio is of CPU time in
// one process, so a slow machine slows both sides: work that grows with the links stays near 16
// times, a search of the links for each link passes 200, and the bound leaves room for a
// collection that the tests beside this one start.
func TestTheLinksOfAnUpdateTakeTimeThatGrowsWithTheirNumber(t *testing.T) {
	t.Parallel()
	const full, scale, bound = 32000, 16, 100
	read := func(count int) func() func() {
		links := make([]any, count)
		for index := range links {
			links[index] = fmt.Sprintf("https://a.b/%05d", index)
		}
		arguments := apitest.GoingArguments(t, map[string]any{"issue": apitest.CapabilityTitled, "external_links": links})
		return cputest.Again(func() { requestkit.CommandCallOfForTest("dispatch_issue_update", arguments) })
	}
	growth, small, large := cputest.Growth(3, scale, read(full/scale), read(full))
	if growth >= bound {
		t.Errorf("the CPU time grew %.1f times, from %v for %d reads of %d links to %v for one read of %d; want less than %d times",
			growth, small, scale, full/scale, large, full, bound)
	}
	t.Logf("%d links %d times %v, %d links once %v: %.1f times", full/scale, scale, small, full, large, growth)
}

// A kind that the check does not judge would leave an upload denied that its call may store.
func TestAFileUploadIsJudgedAsEachKindThatIsStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var constraint string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.artifacts'::regclass and conname = 'artifacts_kind_check'`).Scan(&constraint); err != nil {
		t.Fatalf("read the kinds an artifact may have: %v", err)
	}
	var stored, judged []string
	for _, kind := range regexp.MustCompile(`'(\w+)'`).FindAllStringSubmatch(constraint, -1) {
		stored = append(stored, kind[1])
	}
	for _, file := range legion.OneFileOfEachKindForTest {
		kind, _ := documents.ArtifactKindForTest(file.ContentType, file.ContentType, file.Content)
		judged = append(judged, kind)
	}
	slices.Sort(stored)
	slices.Sort(judged)
	if !slices.Equal(judged, stored) {
		t.Errorf("the check judges a file as each of %v, and an artifact's kind is one of %v (%s)", judged, stored, constraint)
	}
}

func documentNames(slug, file string) map[string]string {
	return map[string]string{"slug": slug, "file name": file}
}

func requireDocumentJudgedByAnyName(t *testing.T, rig testserver.CapabilityRig, person apitest.CredentialClass, documents []documentForms) {
	t.Helper()
	for _, forms := range documents {
		t.Run(forms.name, func(t *testing.T) {
			targets := func(document string) map[string]string {
				named := map[string]string{}
				for name, owner := range forms.owner {
					named[name] = owner
				}
				if document != "" {
					named["artifact"] = document
				}
				return named
			}
			for _, class := range append(rig.Classes, person) {
				byID := apitest.OneStep(t, class.Name+" by id", rig.Ask(t, class, forms.command, targets(forms.id), forms.policy).Answer)
				if class.Name == "person-broker" && byID.Verdict == "at-call" {
					t.Fatalf("the verdict by id is %+v, and two at-call answers prove no equal verdict", byID)
				}
				for form, name := range forms.named {
					byName := apitest.OneStep(t, class.Name+" by "+form, rig.Ask(t, class, forms.command, targets(name), forms.policy).Answer)
					if byName.Path == "" && byName.Verdict == "denied" {
						byName.Path = byID.Path
					}
					if byName != byID {
						t.Errorf("%s by its %s %q answered %+v, and by its id %+v", class.Name, form, name, byName, byID)
					}
				}
			}
		})
	}
}

func TestADocumentByItsNameGetsTheVerdictOfItsID(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	open, closed := matrixDocumentIssue(matrixDocumentsOpen), matrixDocumentIssue(matrixDocumentsClosed)
	broken := matrixDocumentIssue(matrixDocumentsBrokenSpec)
	requireDocumentJudgedByAnyName(t, rig, person, []documentForms{
		{name: "an edit of a closed issue's document", command: "dispatch_doc_edit", owner: map[string]string{"issue": closed},
			id: rig.RowID(t, matrixDocumentOf(closed, matrixClosedDocument)["artifact"]), named: documentNames("closed-md", matrixClosedDocument), policy: map[string]any{"ops": matrixEditOps}},
		{name: "an edit of a closed issue's spec", command: "dispatch_doc_edit", owner: map[string]string{"issue": closed},
			id: rig.RowID(t, matrixSpecOf(closed)["artifact"]), named: map[string]string{"slug": "spec", "default": ""}, policy: map[string]any{"ops": matrixEditOps}},
		{name: "an approval request of an issue's document", command: "dispatch_request_approval", owner: map[string]string{"issue": open},
			id: rig.RowID(t, matrixDocument(matrixEdited)["artifact"]), named: documentNames("edited-md", matrixEdited)},
		{name: "an approval request of a spec that breaks the form", command: "dispatch_request_approval", owner: map[string]string{"issue": broken},
			id: rig.RowID(t, matrixSpecOf(broken)["artifact"]), named: map[string]string{"slug": "spec", "default": ""}},
		{name: "a plan's review", command: "dispatch_plan_approve", owner: map[string]string{"issue": open},
			id: rig.RowID(t, matrixDocument(matrixPlan)["artifact"]), named: map[string]string{"slug": "plan-md", "file name": matrixPlan, "default": ""}, policy: map[string]any{"version": 1}},
		{name: "a deletion of an issue's document", command: "dispatch_artifact_delete", owner: map[string]string{"issue": open},
			id: rig.RowID(t, matrixDocument(matrixUntouched)["artifact"]), named: documentNames("untouched-md", matrixUntouched)},
	})
}

func TestADocumentByItsNameGetsTheVerdictOfItsIDInAThreadOrARestore(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "asks", "comments", "uploads")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	deletedOn := matrixUpload(matrixUploadDeleted)
	requireDocumentJudgedByAnyName(t, rig, person, []documentForms{
		{name: "a comment on a project's document", command: "dispatch_comment", owner: map[string]string{"project": matrixComments},
			id: rig.RowID(t, matrixProjectDocumentID), named: documentNames("matrix-notes", matrixProjectDocumentName), policy: map[string]any{"body": "By any name."}},
		{name: "an ask about a project's document", command: "dispatch_ask", owner: map[string]string{"project": matrixAsks},
			id: rig.RowID(t, matrixAskedArtifact(matrixAskedDocument)["artifact"]), named: documentNames("matrix-asked-md", matrixAskedDocument), policy: map[string]any{"question": "By which name?"}},
		{name: "a restore of an issue's document", command: "dispatch_artifact_restore", owner: map[string]string{"issue": deletedOn},
			id: rig.RowID(t, matrixDocumentOf(deletedOn, matrixDeletedDocument)["artifact"]), named: documentNames("deleted-notes-md", matrixDeletedDocument)},
	})
}

func TestALimitedTokenLearnsNothingOfANamedDocument(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	rig, _ := newHiddenPairRig(t, fixture, "person-broker")
	rig.RowID(t, matrixDocument(matrixEdited)["artifact"])
	classes := []apitest.CredentialClass{deployCapabilityCaller(t, rig), rig.Class(t, "results-only"), rig.Class(t, "read-only-broker"), rig.Class(t, "read-only-personal")}
	for _, class := range classes {
		answers := map[string]string{}
		for _, name := range []string{matrixEdited, "edited-md", "no-such-document", ""} {
			targets := map[string]string{"issue": matrixDocumentIssue(matrixDocumentsOpen), "artifact": name}
			if name == "" {
				delete(targets, "artifact")
			}
			answered := rig.Ask(t, class, "dispatch_doc_edit", targets, map[string]any{"ops": matrixEditOps})
			if step := apitest.OneStep(t, class.Name, answered.Answer); step.Verdict != "denied" || step.Path != "" {
				t.Errorf("%s about %q answered %+v, want a denied step with no path", class.Name, name, step)
			}
			answers[answered.Response.Body.String()] = name
		}
		if len(answers) != 1 {
			t.Errorf("%s got %d different answers about documents that exist and one that does not: %v", class.Name, len(answers), answers)
		}
	}
}

const (
	hiddenDocumentSlug  = "hidden-notes-md"
	hiddenDocumentName  = "Hidden notes.md"
	hiddenDocumentTwice = "Twice named.md"
)

func seedHiddenDocuments(t *testing.T, twin *testserver.BrokerTokenRig) {
	t.Helper()
	for _, owner := range []any{apitest.CapabilityPrivateIssue, nil} {
		for slug, name := range map[string]string{hiddenDocumentSlug: hiddenDocumentName, "twice-named-md": hiddenDocumentTwice, "twice-named-md-2": hiddenDocumentTwice} {
			apitest.SeedExec(t, twin.Database, "store the private document "+slug,
				`insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ($1, $2, $3, $4, 'doc', $5::jsonb)`,
				owner, apitest.PrivateTestProject, slug, name, apitest.IdPrefixAuthor)
		}
	}
}

// requireHiddenOwnersAnsweredAsMissing asks about documents by name on an owner that the caller may
// not read and on one that does not exist, and wants one answer, byte for byte but for the owner.
func requireHiddenOwnersAnsweredAsMissing(t *testing.T, rig testserver.CapabilityRig, class apitest.CredentialClass) {
	t.Helper()
	anchor := func(name string) map[string]any { return map[string]any{"artifact": name, "quote": "A passage"} }
	for _, tool := range []struct {
		command string
		policy  map[string]any
		byPath  bool
		owners  []string
	}{
		{command: "dispatch_doc_edit", policy: map[string]any{"ops": matrixEditOps}, byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_request_approval", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_plan_approve", policy: map[string]any{"version": 1}, byPath: true, owners: []string{"issue"}},
		{command: "dispatch_artifact_delete", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_artifact_restore", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_comment", policy: map[string]any{"body": "On a passage.", "quote": "A passage"}, owners: []string{"issue", "project"}},
		{command: "dispatch_ask", policy: map[string]any{"question": "Does the passage hold?"}, owners: []string{"issue", "project"}},
		{command: "dispatch_suggest", policy: map[string]any{"quote": "A passage", "replace_with": "Another"}, owners: []string{"issue", "project"}},
	} {
		for _, owner := range tool.owners {
			hidden, missing, readable := apitest.CapabilityPrivateIssue, apitest.MissingIssue, apitest.CapabilityTitled
			if owner == "project" {
				hidden, missing, readable = apitest.PrivateTestProject, apitest.MissingProject, apitest.BrokerTestProject
			}
			ask := func(key, name string) string {
				targets, policy := map[string]string{owner: key}, mergeMap(tool.policy, nil)
				if tool.command == "dispatch_ask" && owner == "issue" && name != "" {
					policy["anchor"] = anchor(name)
				} else if name != "" {
					targets["artifact"] = name
				}
				return strings.ReplaceAll(rig.Ask(t, class, tool.command, targets, policy).Response.Body.String(), key, "<owner>")
			}
			answers := map[string]string{}
			for _, name := range []string{hiddenDocumentSlug, hiddenDocumentName, hiddenDocumentTwice, "no-such-document", ""} {
				what := class.Name + ": " + tool.command + " by " + owner + " and " + name
				answer := ask(hidden, name)
				if other := ask(missing, name); answer != other {
					t.Errorf("%s: a hidden owner answers %s, and a missing one %s", what, answer, other)
				}
				if name != "" {
					answers[answer] = name
				}
			}
			if len(answers) != 1 {
				t.Errorf("%s: %s by %s answers %d ways about the names of one hidden owner: %v", class.Name, tool.command, owner, len(answers), answers)
			}
			if answer := ask(readable, "no-such-document"); tool.byPath && answers[answer] == "" {
				t.Errorf("%s: %s by %s answers %s for a name that a readable owner lacks, and %v for a hidden owner", class.Name, tool.command, owner, answer, answers)
			}
		}
	}
}

func requireHiddenReferenceAnsweredAsMissing(t *testing.T, rig testserver.CapabilityRig, class apitest.CredentialClass) {
	t.Helper()
	apitest.SeedExec(t, rig.Check.Database, "the private issue's GitHub link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`,
		apitest.CapabilityPrivateIssue, "https://github.com/acme/matrix/issues/8020")
	for _, tool := range []struct {
		command string
		policy  map[string]any
	}{
		{"dispatch_issue_update", map[string]any{"title": "Renamed by reference"}},
		{"dispatch_comment", map[string]any{"body": "By reference."}},
		{"dispatch_message", map[string]any{"body": "By reference."}},
		{"dispatch_doc_edit", map[string]any{"ops": matrixEditOps}},
	} {
		ask := func(reference string) string {
			return rig.Ask(t, class, tool.command, map[string]string{"issue": reference}, tool.policy).Response.Body.String()
		}
		if hidden, missing := ask("acme/matrix#8020"), ask("acme/matrix#8021"); hidden != missing {
			t.Errorf("%s: %s of a hidden issue's GitHub reference answers %s, and of a reference that no issue links %s", class.Name, tool.command, hidden, missing)
		}
	}
}
