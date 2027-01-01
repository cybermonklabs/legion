//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// commandRequest is a request as packages/envoy-client's dispatch command sends it, written out by
// hand, so a mistake of the catalogue that plans calls cannot hide in it.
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

func (sent commandRequest) Serve(t *testing.T, rig testserver.WriteRig, class apitest.CredentialClass) apitest.CallResult {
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
	response := rig.Serve(request)
	result := apitest.CallResult{Status: response.Code, Body: response.Body.String(), Method: sent.method, Path: sent.path}
	if response.Code >= http.StatusBadRequest {
		result.Code = apitest.GateRefusalOf(response).Code
	}
	return result
}

type commandCase struct {
	name  string
	class apitest.CredentialClass
	want  apitest.CallWant
	sent  commandRequest
}

func requireCommandCalls(t *testing.T, rig testserver.WriteRig, cases []commandCase) {
	t.Helper()
	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			apitest.RequireCall(t, each.name, each.sent.Serve(t, rig, each.class), each.want)
		})
	}
}

func pictureOf(issue string) string {
	return "![shot.png](dispatch://" + issue + "/artifact/shot-png@v1)"
}

func TestEachRequestTheCommandSends(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "comments", "issues")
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
	requireCommandCalls(t, rig, []commandCase{
		{name: "an empty parent, repository and due date clear", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssueOwnP0, body: map[string]any{"parent": nil, "repo": nil, "due_date": nil}}},
		{name: "a comment by its link", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + matrixBrokerSessionComment, body: map[string]any{"body": "Reworded by its link."}}},
		{name: "a comment of a document by its link", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentComment + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a comment by a link two comments answer to", class: person, want: apitest.CallRefused("ID_AMBIGUOUS"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + apitest.WriteCommentPrefix, body: map[string]any{"body": "Which one?"}}},
		{name: "a comment by a link whose short id a document's comment shares", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixIssueTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a document's comment by a link whose short id an issue's comment shares", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "an ask by a link with a short id", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/asks/" + ask + "/followers/" + apitest.BrokerTestSession, body: map[string]any{}}},
		{name: "a reply to an id of zeros beside a GitHub reference", class: person, want: apitest.CallRefused("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + linked + "/comments",
				body: map[string]any{"body": "To no comment.", "reply_to": "00000000-0000-0000-0000-000000000000"}}},
		{name: "a reply that names only a comment of an issue", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "Where the comment is.", "reply_to": "{" + matrixPersonsComment + "}"}}},
		{name: "a reply that names only a comment of a document", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "Where the comment is.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names only a deleted comment", class: person, want: apitest.CallRefused("POST_DELETED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "To a withdrawn comment.", "reply_to": matrixDeletedComment}}},
		{name: "an issue by its GitHub reference", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + linked, body: map[string]any{"title": "Renamed by its GitHub reference"}}},
		{name: "a reply to a passage of a comment", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On that passage.", "reply_to": anchored, "reply_to_block": "b1"}}},
		{name: "a reply to a passage by a link that escapes its id", class: person, want: apitest.CallRefused("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By an escaped id.", "reply_to": escaped, "reply_to_block": "b1"}}},
		{name: "a reply that names only the link of an issue's comment", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a link alone.", "reply_to": matrixPersonsComment}}},
		{name: "a reply that names only the link of a document's comment", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By a link alone.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names a document's comment by the document's file name", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + projectDocument + "/comments",
				body: map[string]any{"body": "By a file name.", "reply_to": matrixDocumentComment}}},
		{name: "a reply that names only a passage of a comment", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On that passage.", "reply_to": anchored, "reply_to_block": "b1"}}},
		{name: "a reply to a comment by a short id", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a short id.", "reply_to": matrixIssueTwin}}},
		{name: "a reply to a comment by a short id without its hyphen", class: person, want: apitest.CallRefused("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By no start.", "reply_to": strings.ReplaceAll(matrixIssueTwin, "-", "")[:12]}}},
		{name: "a reply that names only a link with a short id", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a link's short id.", "reply_to": matrixIssueTwin}}},
		{name: "a reply to a passage the comment lacks", class: person, want: apitest.CallRefused("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On no passage.", "reply_to": anchored, "reply_to_block": "b9"}}},
		{name: "a reply to a part of an ask", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "On that part.", "ask_id": ask, "reply_to_block": "b1"}}},
		{name: "a reply to an ask by a short id", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a short id.", "ask_id": ask}}},
		{name: "a reply that mentions a session, to an ask whose id is in quotes", class: person, want: apitest.CallRefused("ASK_ID_INPUT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By an id in quotes.", "ask_id": `"` + ask + `"`, "mentions": []any{map[string]any{"target": "session:" + apitest.UnreadableRowRecipient}}}}},
		{name: "a comment of a picture alone", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments", body: map[string]any{"body": pictureOf(commented)}}},
		{name: "an ask of a picture alone", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": pictureOf(commented)}}},
		{name: "an ask of a reference alone", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": "\n\nRef: dispatch://" + anchors}}},
		{name: "an ask whose question holds its reference", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Does dispatch://" + anchors + " hold? ")}}},
		{name: "an ask that the line of its reference takes past the bound", class: person, want: apitest.CallRefused("CAP_EXCEEDED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Which way? ") + "\n\nRef: dispatch://" + anchors}}},
		{name: "an ask that the line of a picture takes past the bound", class: person, want: apitest.CallAnswers(http.StatusBadRequest, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/asks", body: map[string]any{"question": atTheBound("Which picture? ") + "\n\n" + pictureOf(commented)}}},
		{name: "a quote of a document by its file name", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On the heading.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "an ask about a quote of a document by its file name", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/asks",
				body: map[string]any{"question": "Does the heading hold?", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on a project document by its file name", class: scoped, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + rig.RowID(t, matrixProjectDocumentID) + "/comments", body: map[string]any{"body": "On the document."}}},
		{name: "a comment whose owner is in ref", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By ref.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on the project document that ref names", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + rig.RowID(t, matrixProjectDocumentID) + "/comments", body: map[string]any{"body": "By ref alone."}}},
		{name: "a comment on an issue's document that names no issue", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By the session's issue.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment's mentions", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "To a session.", "mentions": []any{map[string]any{"target": "session:" + apitest.UnreadableRowRecipient}}}}},
		{name: "an issue's new link", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssueTitled, body: map[string]any{"external_links": []any{map[string]any{"url": link}}}}},
		{name: "a link another issue holds", class: person, want: apitest.CallRefused("EXTERNAL_LINK_TAKEN"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssuePriorityTwo,
				body: map[string]any{"external_links": []any{map[string]any{"url": "https://github.com/Acme/Matrix/pull/9"}}}}},
		{name: "a close beside a new link", class: person, want: apitest.CallAnswers(http.StatusOK, ""),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssueKeyed,
				body: map[string]any{"external_links": []any{map[string]any{"url": link + "2"}}, "status": "done"}}},
		{name: "an issue's links taken away", class: browser, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssueControlled, body: map[string]any{"external_links": []any{}}}},
	})
}

func TestEachRequestTheCommandSendsOfAMessage(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "messages")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	posted, message := matrixMessagedKey(matrixMessagedIssue), matrixMessageID(matrixRootMessage)
	requireCommandCalls(t, rig, []commandCase{
		{name: "a message in reply to a link", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "By its link.", "in_reply_to": message}}},
		{name: "a message in reply to an id in another spelling", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "By a URN.", "in_reply_to": message}}},
		{name: "a message in reply to a passage whose id a full stop ends", class: person, want: apitest.CallRefused("INVALID_MESSAGE"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On no passage.", "in_reply_to": message, "in_reply_to_block": "b1."}}},
		{name: "a message of a picture alone", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages", body: map[string]any{"body": pictureOf(posted)}}},
		{name: "a message in reply to a link that names no issue of its own", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On the session's issue.", "in_reply_to": message}}},
		{name: "a message in reply to a passage the message lacks", class: person, want: apitest.CallRefused("INVALID_MESSAGE"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On no passage.", "in_reply_to": message, "in_reply_to_block": "b9"}}},
	})
}

func TestEachRequestTheCommandSendsOfAnUpload(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "uploads")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	uploaded := matrixUpload(matrixUploadOverAFile)
	proveWriteSessions(t, rig)
	personal := rig.Class(t, "writing-personal")
	otherActor, err := json.Marshal(apitest.NamedSession(apitest.SessionPersonOtherSession))
	if err != nil {
		t.Fatal(err)
	}
	requireCommandCalls(t, rig, []commandCase{
		{name: "a file over a file", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + uploaded + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixUploadedFile}, contentType: "text/plain", content: "The next version of the file.\n"}}},
		{name: "a file under a new name", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/projects/" + matrixUploads + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "matrix-new-file.txt", "summary": "A first version."}, contentType: "text/plain", content: "A new file.\n"}}},
		{name: "a file of an issue's plan", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadRoleName) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "plan.md"}, contentType: "text/markdown", content: "# Plan\n\nThe first step.\n"}}},
		{name: "a file on a closed issue", class: person, want: apitest.CallRefused("ISSUE_CLOSED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadClosed) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "late.txt"}, contentType: "text/plain", content: "Too late.\n"}}},
		{name: "a file under a deleted document's name", class: person, want: apitest.CallRefused("ARTIFACT_DELETED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadDeleted) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixDeletedDocument}, contentType: "text/markdown", content: "# Back\n"}}},
		{name: "a file beside content before a foreign actor", class: personal, want: apitest.CallRefused("ARTIFACT_INPUT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + uploaded + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "shape.txt", "content": "Inline text.", "actor": string(otherActor)},
					contentType: "text/plain", content: "File text.\n"}}},
		{name: "an upload that names no owner", class: person, want: apitest.CallAnswers(http.StatusCreated, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadEmpty) + "/artifacts",
				body: map[string]any{"name": "matrix-unowned.md", "content": "# Unowned\n"}}},
	})
}

func TestEachRequestTheCommandSendsOfAnEditOrAResult(t *testing.T) {
	fixture := fillWriteMatrixAlone(t, "documents", "records")
	t.Parallel()
	rig, person := newHiddenPairRig(t, fixture, "person-broker")
	scoped, reader, edited := rig.Class(t, "project-scoped"), rig.Class(t, "read-only-broker"), rig.RowID(t, matrixDocument(matrixEdited)["artifact"])
	requireCommandCalls(t, rig, []commandCase{
		{name: "a document edit by a name with no owner", class: scoped, want: apitest.CallAnswers(http.StatusOK, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit by a name with no owner, by a reader", class: reader, want: apitest.CallRefused("READ_ONLY_TOKEN"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit whose document is in ref", class: person, want: apitest.CallAnswers(http.StatusOK, ""),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a result's role", class: person, want: apitest.CallTaken(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUnlinked(matrixUnlinkedChecks) + "/results",
				body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "fail"}}},
	})
}

func TestADelegatedTokenCommentsOnAnIssuesDocumentThroughItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	const quoted = "Words that a delegated token quotes."
	response := rig.Serve(rig.Class(t, "browser").Request(t, http.MethodPost, "/api/v1/issues/"+apitest.WriteIssueTitled+"/artifacts",
		map[string]any{"name": "delegated.md", "content": "# Delegated\n\n" + quoted + "\n"}))
	apitest.RequireTaken(t, "write the issue's document", response, http.StatusCreated)
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact.ID
	call := commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + apitest.WriteIssueTitled + "/comments",
		body: map[string]any{"body": "On those words.", "anchor": map[string]any{"artifact": document, "quote": quoted}}}.Serve(t, rig, rig.Class(t, "delegated"))
	apitest.RequireCall(t, "a delegated comment on an issue's document", call, apitest.CallAnswers(http.StatusCreated, ""))
}

func TestACloseBesideNewLinksUnderADoneParentIsTaken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}})
	apitest.RequireTaken(t, "close the parent", rig.Serve(rig.Class(t, "browser").Request(t, http.MethodPatch, "/api/v1/issues/"+apitest.WriteIssueTitled,
		map[string]any{"status": "done"})), http.StatusOK)
	call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.WriteIssuePriorityTwo,
		body: map[string]any{"status": "done", "parent": apitest.WriteIssueTitled, "external_links": []any{map[string]any{"url": "https://github.com/acme/matrix/issues/702"}}}}.Serve(t, rig, rig.Class(t, "person-broker"))
	apitest.RequireCall(t, "a close beside a new link and a done parent", call, apitest.CallAnswers(http.StatusOK, ""))
}
