//go:build testhooks

package writes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const matrixComments = "MXCOM"

const (
	matrixCommentedIssue = iota + 1
	matrixClosedCommentIssue
	matrixAnchorIssue
)

func matrixCommentsIssue(number int) string {
	return matrixComments + "-" + strconv.Itoa(number)
}

const (
	matrixPersonsComment       = "c0aa0000-0000-4000-8000-000000000001"
	matrixBrokerSessionComment = "c0aa0000-0000-4000-8000-000000000002"
	matrixActingSessionComment = "c0aa0000-0000-4000-8000-000000000003"
	matrixOtherSessionComment  = "c0aa0000-0000-4000-8000-000000000004"
	matrixDeletedComment       = "c0aa0000-0000-4000-8000-000000000005"
	matrixOpenComment          = "c0aa0000-0000-4000-8000-000000000006"
	matrixOpenCommentForActor  = "c0aa0000-0000-4000-8000-000000000007"
	matrixResolvedOnClosed     = "c0aa0000-0000-4000-8000-000000000008"
	matrixDocumentComment      = "c0aa0000-0000-4000-8000-000000000009"
	matrixGoneAnchorComment    = "c0aa0000-0000-4000-8000-00000000000a"
	matrixGoneAnchorRoot       = "c0aa0000-0000-4000-8000-00000000000b"
	matrixResolvedAnchoredRoot = "c0aa0000-0000-4000-8000-00000000000c"
	matrixDocumentAnchoredRoot = "c0aa0000-0000-4000-8000-00000000000d"
	matrixDocumentGoneRoot     = "c0aa0000-0000-4000-8000-00000000000e"
	matrixUnreadPost           = "c0aa0000-0000-4000-8000-00000000000f"
	matrixReadersPost          = "c0aa0000-0000-4000-8000-000000000010"
	matrixAskThreadComment     = "c0aa0000-0000-4000-8000-000000000011"
	matrixPrivateAgentsPost    = "c0aa0000-0000-4000-8000-000000000012"
	matrixIssueTwin            = matrixTwinPrefix + "-0000-4000-8000-000000000001"
	matrixDocumentTwin         = matrixTwinPrefix + "-0000-4000-8000-000000000002"
	matrixTwinPrefix           = "c0aa0001"
)

const (
	matrixAnchoredQuote  = "The first sentence the matrix anchors a comment to."
	matrixPendingQuote   = "The second sentence a pending suggestion replaces."
	matrixAcceptedQuote  = "The third sentence an accepted suggestion replaced."
	matrixAnchorDocument = "# Matrix anchors\n\n" + matrixAnchoredQuote + "\n\n" + matrixPendingQuote + "\n\n" + matrixAcceptedQuote + "\n"
)

const (
	matrixProjectDocumentName = "Matrix notes"
	matrixDeletedDocumentName = "Matrix notes deleted"
	matrixAnchorDocumentName  = "Matrix anchors"
	matrixDeletedAnchorsName  = "Matrix anchors deleted"
	matrixAskQuestion         = "Which sentence should the matrix keep?"
	matrixAnchoredBody        = "A comment anchored to the first sentence."
	matrixAnchoredReplyBody   = "A reply in the thread anchored to the first sentence."
	matrixPendingReplacement  = "The second sentence as the suggestion writes it."
	matrixAcceptedReplacement = "The third sentence as the accepted suggestion wrote it."
)

const (
	matrixProjectDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixProjectDocumentName + `'`
	matrixDeletedDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixDeletedDocumentName + `'`
	matrixIssueDocumentID  = `select id::text from artifacts where issue_key = '` + matrixComments + `-3' and name = '` + matrixAnchorDocumentName + `'`
	matrixAnchoredID       = `select id::text from comments where issue_key = '` + matrixComments + `-3' and body = '` + matrixAnchoredBody + `'`
	matrixAnchoredReplyID  = `select id::text from comments where issue_key = '` + matrixComments + `-3' and body = '` + matrixAnchoredReplyBody + `'`
	matrixPendingID        = `select id::text from comments where suggestion->>'replace_with' = '` + matrixPendingReplacement + `'`
	matrixAcceptedID       = `select id::text from comments where suggestion->>'replace_with' = '` + matrixAcceptedReplacement + `'`
	matrixDeletedAnchorsID = `select id::text from artifacts where issue_key = '` + matrixComments + `-3' and name = '` + matrixDeletedAnchorsName + `'`
	matrixAskID            = `select id::text from asks where issue_key = '` + matrixComments + `-1' and question = '` + matrixAskQuestion + `'`
	matrixPrivateAskID     = `select id::text from asks where issue_key = '` + apitest.WriteIssuePrivate + `'`
)

var _ = registerWriteMatrixFamily(writeMatrixFamily{
	name:    "comments",
	private: apitest.PrivateTestProject,
	public:  matrixComments,
	fill:    fillWriteMatrixComments,
	cases:   writeMatrixCommentsCases,
	tests:   []func(*testing.T){TestWriteMatrixComments1, TestWriteMatrixComments2},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments1,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments2,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments3,
	},
})

func TestWriteMatrixComments1(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	runWriteMatrix(t, "comments")
}

func TestWriteMatrixComments2(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	runWriteMatrix(t, "comments")
}

func TestAStateThatACommentHoldsAlready(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["comments"], "browser")
	accepted := rig.RowID(t, matrixAcceptedID)
	apitest.SeedExec(t, rig.Database, "another person resolved the accepted suggestion's thread since",
		`update comments set resolved_by = '{"kind":"user","id":"matrix-resolver"}' where id = $1`, accepted)
	for _, row := range []struct {
		name, id, state string
		want            apitest.CallWant
	}{
		{"open on a reply that is open", rig.RowID(t, matrixAnchoredReplyID), "open", apitest.CallRefused("INVALID_COMMENT")},
		{"open on an open comment of an ask's thread", matrixAskThreadComment, "open", apitest.CallRefused("INVALID_COMMENT")},
		{"open on an open root", matrixOpenComment, "open", apitest.CallTaken()},
		{"accepted from the person who accepted it", accepted, "accepted", apitest.CallTaken()},
	} {
		call := rig.SendCall(t, rig.class, http.MethodPut, "/api/v2/comments/{id}/state", "/api/v2/comments/"+row.id+"/state", map[string]string{"state": row.state})
		apitest.RequireCall(t, row.name, call, row.want)
	}
}

func TestADirectPostIsJudgedAsItsWritesWhileNoProjectIsPrivate(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	family := writeMatrixFamilies["comments"]
	rig := newWriteMatrixRig(t, family, "browser")
	leaveNoPrivateProject(t, rig.WriteRig)
	for _, class := range rig.Classes {
		t.Run(class.Name, func(t *testing.T) {
			for _, each := range family.cases {
				if post := each.targets["comment"]; post == matrixUnreadPost || post == matrixReadersPost {
					each.want = matrixReadersPostWant
					if strings.HasSuffix(each.tool, "follow") {
						each.want = matrixFollowPostWant
					}
					writeMatrixRig{WriteRig: rig.WriteRig, class: class}.Run(t, each)
				}
			}
		})
	}
}

func TestAReplyToACommentItsCallerMayNotRead(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	matrix := newWriteMatrixRig(t, writeMatrixFamilies["comments"], "project-scoped")
	rig, scoped := matrix.WriteRig, matrix.class
	rig.RequireRowsHeld(t, "a reply to a private comment", apitest.WriteCommentPrivate)
	for _, row := range []struct {
		name, issue string
		want        apitest.CallWant
	}{
		{"on an issue the caller writes", matrixCommentsIssue(matrixCommentedIssue), apitest.CallAnswers(http.StatusBadRequest, "INVALID_COMMENT")},
		{"on the private project's issue", apitest.WriteIssuePrivate, apitest.CallAnswers(http.StatusForbidden, "PROJECT_SCOPE")},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := map[string]string{}
			for _, replyTo := range []string{apitest.WriteCommentPrivate, writeMissingID} {
				call := rig.MakeCall(t, scoped, "dispatch_comment", map[string]any{"issue": row.issue, "reply_to": replyTo, "body": "A reply."}, nil)
				apitest.RequireCall(t, "a reply to "+replyTo, call, row.want)
				answers[replyTo] = strings.ReplaceAll(call.Body, replyTo, "<comment>")
			}
			if hidden, missing := answers[apitest.WriteCommentPrivate], answers[writeMissingID]; hidden != missing {
				t.Errorf("the reply to the private comment answered %s, and the reply to a missing one %s, want one answer", hidden, missing)
			}
		})
	}
	writer := rig.Class(t, "person-broker")
	document := rig.RowID(t, matrixProjectDocumentID)
	for what, arguments := range map[string]map[string]any{
		"a reply on the project document": {"artifact": document, "reply_to": matrixDocumentComment, "body": "A reply."},
		"a reply on an issue":             {"issue": matrixCommentsIssue(matrixCommentedIssue), "reply_to": matrixPersonsComment, "body": "A reply."},
	} {
		apitest.RequireCall(t, what, rig.MakeCall(t, writer, "dispatch_comment", arguments, nil), apitest.CallTaken())
	}
}

func fillWriteMatrixComments(t *testing.T, fill writeMatrixFill) error {
	apitest.RequireTaken(t, "create project "+matrixComments, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": matrixComments, "name": matrixComments}), http.StatusCreated)
	for number, title := range []string{
		matrixCommentedIssue:     "An issue the matrix comments on",
		matrixClosedCommentIssue: "An issue the matrix closes over a resolved comment",
		matrixAnchorIssue:        "An issue whose document holds the matrix's anchors",
	} {
		if number == 0 {
			continue
		}
		created := apitest.CreatedIssue(t, "file "+matrixCommentsIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": matrixComments, "title": title, "force": true}))
		if created.Key != matrixCommentsIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixCommentsIssue(number))
		}
	}
	made := func(what string, response *httptest.ResponseRecorder) (string, error) {
		if response.Code != http.StatusCreated {
			return "", fmt.Errorf("%s answered %d %s, want 201", what, response.Code, response.Body)
		}
		var created struct {
			ID       string `json:"id"`
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
			return "", fmt.Errorf("read what %s made: %w", what, err)
		}
		if created.Artifact.ID != "" {
			return created.Artifact.ID, nil
		}
		return created.ID, nil
	}
	issueDocument, err := made("the anchors' document", fill.AsPerson(t, http.MethodPost, "/api/v1/issues/"+matrixCommentsIssue(matrixAnchorIssue)+"/artifacts",
		map[string]any{"name": matrixAnchorDocumentName, "content": matrixAnchorDocument}))
	if err != nil {
		return err
	}
	projectDocument, err := made("the project document", fill.AsPerson(t, http.MethodPost, "/api/v1/projects/"+matrixComments+"/artifacts",
		map[string]any{"name": matrixProjectDocumentName, "content": "# Matrix notes\n\nA note the matrix comments on.\n"}))
	if err != nil {
		return err
	}
	deletedDocument, err := made("the deleted project document", fill.AsPerson(t, http.MethodPost, "/api/v1/projects/"+matrixComments+"/artifacts",
		map[string]any{"name": matrixDeletedDocumentName, "content": "# Matrix notes deleted\n\nA note an earlier build deleted.\n"}))
	if err != nil {
		return err
	}
	apitest.MarkDeleted(t, fill.database, deletedDocument, 1)
	deletedAnchors, err := made("the anchors' deleted document", fill.AsPerson(t, http.MethodPost, "/api/v1/issues/"+matrixCommentsIssue(matrixAnchorIssue)+"/artifacts",
		map[string]any{"name": matrixDeletedAnchorsName, "content": "# Matrix anchors deleted\n\nA sentence of a deleted document.\n"}))
	if err != nil {
		return err
	}
	apitest.MarkDeleted(t, fill.database, deletedAnchors, 1)
	asked := apitest.CreateIssueAsk(t, fill.handler, matrixCommentsIssue(matrixCommentedIssue), matrixAskQuestion)
	person := `{"kind":"user","id":"` + apitest.BrokerTestPerson + `"}`
	session := func(id string) string { return `{"kind":"session","id":"` + id + `"}` }
	for _, comment := range []struct{ id, issue, author, body string }{
		{matrixPersonsComment, matrixCommentsIssue(matrixCommentedIssue), person, "A comment the person wrote."},
		{matrixBrokerSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(apitest.BrokerTestSession), "A comment the broker's session wrote."},
		{matrixActingSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(apitest.WriteActingSession), "A comment the acting session wrote."},
		{matrixOtherSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(matrixOtherSession["id"].(string)), "A comment a session no class proves wrote."},
		{matrixDeletedComment, matrixCommentsIssue(matrixCommentedIssue), person, ""},
		{matrixOpenComment, matrixCommentsIssue(matrixCommentedIssue), person, "An open comment the matrix resolves."},
		{matrixOpenCommentForActor, matrixCommentsIssue(matrixCommentedIssue), person, "An open comment a resolve naming another session asks about."},
		{matrixResolvedOnClosed, matrixCommentsIssue(matrixClosedCommentIssue), person, "A comment the person resolved before the issue closed."},
		{matrixIssueTwin, matrixCommentsIssue(matrixCommentedIssue), person, "A comment whose id begins as a document comment's does."},
	} {
		if err := fill.Exec("comment "+comment.id, `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			comment.id, comment.issue, comment.author, comment.body); err != nil {
			return err
		}
	}
	if err := fill.Exec("the comment in the ask's thread", `insert into comments (id, issue_key, ask_id, author, body) values ($1::uuid, $2, $3::uuid, $4::jsonb, $5)`,
		matrixAskThreadComment, matrixCommentsIssue(matrixCommentedIssue), asked, person, "A comment in the thread of an ask."); err != nil {
		return err
	}
	for _, comment := range []struct{ id, body string }{
		{matrixDocumentComment, "A comment of the project document."},
		{matrixDocumentTwin, "A comment whose id begins as an issue comment's does."},
	} {
		if err := fill.Exec("the document's comment "+comment.id, `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			comment.id, projectDocument, person, comment.body); err != nil {
			return err
		}
	}
	if err := fill.Exec("the deleted comment", `update comments set deleted_at = now(), deleted_by = $2::jsonb where id = $1::uuid`, matrixDeletedComment, person); err != nil {
		return err
	}
	if err := fill.Exec("the resolved comment", `update comments set resolved = true, resolved_by = $2::jsonb, resolved_at = now() where id = $1::uuid`, matrixResolvedOnClosed, person); err != nil {
		return err
	}
	apitest.RequireTaken(t, "close "+matrixCommentsIssue(matrixClosedCommentIssue),
		fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixCommentsIssue(matrixClosedCommentIssue), map[string]any{"status": "done"}), http.StatusOK)
	anchorPath := "/api/v1/issues/" + matrixCommentsIssue(matrixAnchorIssue) + "/comments"
	anchor := func(quote string) map[string]any {
		return map[string]any{"artifact": issueDocument, "quote": quote}
	}
	anchoredRoot, err := made("the anchored comment", fill.AsPerson(t, http.MethodPost, anchorPath,
		map[string]any{"body": matrixAnchoredBody, "anchor": anchor(matrixAnchoredQuote)}))
	if err != nil {
		return err
	}
	if _, err := made("the reply in the anchored thread", fill.AsPerson(t, http.MethodPost, anchorPath,
		map[string]any{"body": matrixAnchoredReplyBody, "reply_to": anchoredRoot})); err != nil {
		return err
	}
	if _, err := made("the pending suggestion", fill.AsPerson(t, http.MethodPost, anchorPath,
		map[string]any{"anchor": anchor(matrixPendingQuote), "suggestion": map[string]any{"replace_with": matrixPendingReplacement}})); err != nil {
		return err
	}
	accepted, err := made("the suggestion the person accepts", fill.AsPerson(t, http.MethodPost, anchorPath,
		map[string]any{"anchor": anchor(matrixAcceptedQuote), "suggestion": map[string]any{"replace_with": matrixAcceptedReplacement}}))
	if err != nil {
		return err
	}
	apitest.RequireTaken(t, "accept the suggestion", fill.AsPerson(t, http.MethodPost, "/api/v1/comments/"+accepted+"/accept", nil), http.StatusOK)
	facts.LetRowsDiffer(t, fill.database.Pool)
	for _, anchored := range []struct {
		id, artifact, body   string
		onDocument, resolved bool
	}{
		{matrixGoneAnchorComment, writeMissingID, "A comment anchored to a document no row holds.", false, false},
		{matrixGoneAnchorRoot, writeMissingID, "A resolved root anchored to a document no row holds.", false, true},
		{matrixResolvedAnchoredRoot, issueDocument, "A resolved root anchored to the anchors' document.", false, true},
		{matrixDocumentAnchoredRoot, projectDocument, "A resolved root of the project document anchored to it.", true, true},
		{matrixDocumentGoneRoot, writeMissingID, "A resolved root of the project document anchored to a document no row holds.", true, true},
	} {
		var issue, document any = matrixCommentsIssue(matrixAnchorIssue), nil
		if anchored.onDocument {
			issue, document = nil, projectDocument
		}
		if err := fill.Exec("comment "+anchored.id, `
			insert into comments (id, issue_key, artifact_id, author, body, anchor)
			values ($1::uuid, $2::text, $3::uuid, $4::jsonb, $5, jsonb_build_object('artifact_id', $6::text, 'mark_id', $7::text, 'quote', $5::text, 'version', 1, 'orphaned', false))`,
			anchored.id, issue, document, person, anchored.body, anchored.artifact, "matrix-mark-"+anchored.id); err != nil {
			return err
		}
		if !anchored.resolved {
			continue
		}
		if err := fill.Exec("resolve "+anchored.id, `update comments set resolved = true, resolved_by = $2::jsonb, resolved_at = now() where id = $1::uuid`,
			anchored.id, person); err != nil {
			return err
		}
	}
	if err := fill.readableSession(apitest.UnreadableRowRecipient, matrixComments); err != nil {
		return err
	}
	for id, session := range map[string]string{matrixUnreadPost: matrixUnreadSession, matrixReadersPost: apitest.UnreadableRowRecipient} {
		if err := fill.Exec("direct post "+id, `
			insert into comments (id, direct_session_id, author, body)
			values ($1::uuid, $2, jsonb_build_object('kind', 'user', 'id', $3::text), 'A post of a direct conversation.')`,
			id, session, apitest.BrokerTestPerson); err != nil {
			return err
		}
	}
	const privateAgent = "ses_matrix_private"
	if err := fill.Exec("the private project's agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, privateAgent, apitest.PrivateTestProject); err != nil {
		return err
	}
	if err := fill.Exec("the post of the private project's agent in the person's conversation", `
		insert into comments (id, direct_session_id, author, body, reply_to, answers)
		select $1::uuid, direct_session_id, jsonb_build_object('kind', 'session', 'id', $2::text), 'A post in the person''s conversation.', id, id
		from comments where id = $3::uuid`,
		matrixPrivateAgentsPost, privateAgent, matrixReadersPost); err != nil {
		return err
	}
	for _, each := range writeMatrixCommentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

func matrixAuthorWant(author []string) func(apitest.CredentialClass) apitest.CallWant {
	byClass := map[string]apitest.CallWant{}
	for _, class := range author {
		byClass[class] = apitest.CallTaken()
	}
	return matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), byClass)
}

var (
	matrixPersonWriters        = []string{"browser"}
	matrixBrokerSessionWriters = []string{"person-broker", "project-scoped", "box-sign-in"}
	matrixActingSessionWriters = []string{"writing-personal", "shared-agent", "service-token"}
)

var matrixPersonRouteGate = map[string]apitest.CallWant{
	"read-only-broker":   apitest.CallRefused("READ_ONLY_TOKEN"),
	"cut":                apitest.CallRefused("READ_ONLY_TOKEN"),
	"read-only-personal": apitest.CallRefused("READ_ONLY_TOKEN"),
	"results-only":       apitest.CallRefused("RESULTS_ONLY_TOKEN"),
	"approve-only":       apitest.CallRefused("APPROVE_ONLY_TOKEN"),
	"service-broker":     apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
	"project-scoped":     apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
	"shared-agent":       apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
	"service-token":      apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
}

var matrixUnreadableTarget = map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")}

func matrixDirectPostWant(writer apitest.CallWant, byClass map[string]apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return func(class apitest.CredentialClass) apitest.CallWant {
		if gate, gated := matrixPersonRouteGate[class.Name]; gated {
			return gate
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

const matrixCommentBody = "The matrix's comment."

var matrixGoneAnchor = apitest.CallAnswers(http.StatusNotFound, "NOT_FOUND")

var (
	matrixUnreadPostWant = matrixIssuesWant(targetHidden,
		map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})
	matrixReadersPostWant = matrixIssuesWant(apitest.CallRefused("NOT_AN_ISSUE_MESSAGE"),
		map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})
	matrixFollowPostWant = matrixAskFollowWant(apitest.CallRefused("NOT_AN_ISSUE_MESSAGE"), matrixUnreadableTarget)
)

var writeMatrixCommentsCases = []writeMatrixCase{
	{tool: "dispatch_comment", state: "on-an-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": matrixPersonsComment, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-owners-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": apitest.WriteCommentPrivate, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": "not-a-comment-id", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": "urn:uuid:" + matrixPersonsComment, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": `"` + matrixPersonsComment + `"`, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-braces",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": "{" + matrixPersonsComment + "}", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-to-a-deleted-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": matrixDeletedComment, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("POST_DELETED"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"reply_to": matrixAnchoredID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, arguments: map[string]any{"reply_to": matrixResolvedAnchoredRoot, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-whose-anchored-document-is-gone",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, arguments: map[string]any{"reply_to": matrixGoneAnchorRoot, "body": matrixCommentBody},
		want: matrixIssuesWant(matrixGoneAnchor, nil)},
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, arguments: map[string]any{"reply_to": matrixDocumentAnchoredRoot, "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-of-the-project-document-whose-anchored-document-is-gone",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, arguments: map[string]any{"reply_to": matrixDocumentGoneRoot, "body": matrixCommentBody},
		want: matrixIssuesWant(matrixGoneAnchor, nil)},
	{tool: "dispatch_comment", state: "turn-outside-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"turn": "agent", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "turn-on-a-reply-to-a-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to": matrixPersonsComment, "turn": "agent", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixIssuesWant(apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil)},
	{tool: "dispatch_comment", state: "missing-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(999)}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "missing-project-document",
		targets: map[string]string{"artifact": writeMissingID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"body": matrixCommentBody},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.CallTaken(), matrixProvingSession)},
	{tool: "dispatch_comment", state: "project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "issue-document",
		lookup: map[string]string{"artifact": matrixIssueDocumentID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("ARTIFACT_LINKED"), nil), delegated: new(apitest.CallRefused("DELEGATION_ONLY_TOKEN"))},
	{tool: "dispatch_comment", state: "deleted-project-document",
		lookup: map[string]string{"artifact": matrixDeletedDocumentID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-quote",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		arguments: map[string]any{"quote": "Matrix anchors", "body": matrixCommentBody},
		want:      matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "anchored-on-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, arguments: map[string]any{"quote": "A note the matrix comments on.", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-deleted-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixDeletedAnchorsID},
		arguments: map[string]any{"quote": "A sentence of a deleted document.", "body": matrixCommentBody},
		want:      matrixIssuesWant(apitest.CallRefused("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "a-quote-with-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, arguments: map[string]any{"quote": "Matrix anchors", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, arguments: map[string]any{"quote": "Matrix anchors", "artifact": "matrix-no-such-document", "body": matrixCommentBody},
		want: matrixIssuesWant(targetHidden, nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixAskID},
		arguments: map[string]any{"turn": "agent", "body": matrixCommentBody},
		want:      matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-issues-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, arguments: map[string]any{"reply_to_ask": "not-an-ask-id", "body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("ASK_ID_INPUT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-its-id-in-quotes",
		targets:   map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)},
		lookup:    map[string]string{"reply_to_ask": `select '"' || id || '"' from (` + matrixAskID + `) asked`},
		arguments: map[string]any{"body": matrixCommentBody}, want: matrixIssuesWant(apitest.CallRefused("ASK_ID_INPUT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallTaken(), nil), delegated: &matrixDelegatedTaken,
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_comment", state: "in-the-delegated-project-naming-a-session",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"body": "[planner](dispatch://agent/s1) please look."},
		want:   matrixIssuesWant(apitest.CallTaken(), nil),
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_comment", state: "in-the-delegated-project-replying-to-another-projects-comment",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"reply_to": apitest.WriteCommentPrivate, "body": matrixCommentBody},
		want:   matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil),
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_comment", state: "in-the-delegated-project-answering-another-projects-ask",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, arguments: map[string]any{"body": matrixCommentBody},
		want:   matrixIssuesWant(apitest.CallRefused("INVALID_COMMENT"), nil),
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_comment", state: "in-the-delegated-project-quoting-no-document",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"quote": "A sentence no document of the issue holds.", "body": matrixCommentBody},
		want:   matrixIssuesWant(apitest.CallRefused("INVALID_ANCHOR"), nil),
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},

	{tool: "dispatch_comment", state: "direct-post",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "direct-reply-in-a-private-conversation",
		targets: map[string]string{"session": matrixUnreadSession}, arguments: map[string]any{"delivery": "btw", "reply_to": matrixUnreadPost, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-outside-its-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "reply_to": matrixPersonsComment, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-to-a-private-projects-agent-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "reply_to": matrixPrivateAgentsPost, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallRefused("INVALID_COMMENT"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_comment", state: "direct-reply-to-an-id-as-a-urn",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "reply_to": "urn:uuid:" + matrixReadersPost, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "reply_to": matrixReadersPost, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_comment", state: "direct-reply-to-a-missing-post",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "reply_to": writeMissingID, "body": matrixCommentBody},
		want: matrixDirectPostWant(apitest.CallRefused("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-post-holding-an-ask-block",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "body": apitest.TheDecisionBlock},
		want: matrixDirectPostWant(apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_suggest", state: "a-quote-of-the-issues-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		arguments: map[string]any{"quote": matrixPendingQuote, "replace_with": "A sentence the matrix suggests."},
		want:      matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_suggest", state: "a-quote-of-the-project-document",
		lookup:    map[string]string{"artifact": matrixProjectDocumentID},
		arguments: map[string]any{"quote": "A note the matrix comments on.", "replace_with": "A note the matrix suggests."},
		want:      matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_suggest", state: "on-a-closed-issue",
		targets:   map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		arguments: map[string]any{"quote": "A sentence of a closed issue.", "replace_with": "A sentence the matrix suggests."},
		want:      matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_suggest", state: "in-the-delegated-project",
		targets:   map[string]string{"issue": apitest.WriteIssueTitled},
		arguments: map[string]any{"quote": "A sentence no document of the issue holds.", "replace_with": "A sentence the matrix suggests."},
		want:      matrixIssuesWant(apitest.CallRefused("INVALID_ANCHOR"), nil),
		listed:    new(apitest.CallRefused("PROJECT_SCOPE"))},

	{tool: "dispatch_edit_comment", state: "persons-comment",
		targets: map[string]string{"comment": matrixPersonsComment}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixAuthorWant(matrixPersonWriters)},
	{tool: "dispatch_edit_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.WriteCommentPrivate}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_edit_comment", state: "broker-sessions-comment",
		targets: map[string]string{"comment": matrixBrokerSessionComment}, arguments: map[string]any{"body": "The broker's session rewords its comment."},
		want: matrixAuthorWant(matrixBrokerSessionWriters)},
	{tool: "dispatch_edit_comment", state: "acting-sessions-comment",
		targets: map[string]string{"comment": matrixActingSessionComment}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixAuthorWant(matrixActingSessionWriters)},
	{tool: "dispatch_edit_comment", state: "deleted-comment",
		targets: map[string]string{"comment": matrixDeletedComment}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallRefused("POST_DELETED")})},
	{tool: "dispatch_edit_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_edit_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_edit_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": matrixGoneAnchor})},
	{tool: "dispatch_edit_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"comment": matrixOpenComment}, arguments: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixIssuesWant(apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil)},
	{tool: "dispatch_edit_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment}, arguments: map[string]any{"body": matrixCommentBody},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.CallTaken(), matrixWithProvingSession(map[string]apitest.CallWant{"browser": apitest.CallRefused("NOT_AUTHOR")}))},
	{tool: "dispatch_edit_comment", state: "missing-comment",
		targets: map[string]string{"comment": writeMissingID}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_edit_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixUnreadPostWant},
	{tool: "dispatch_edit_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost}, arguments: map[string]any{"body": matrixCommentBody},
		want: matrixReadersPostWant},

	{tool: "dispatch_delete_comment", state: "persons-comment",
		targets: map[string]string{"comment": matrixPersonsComment},
		want:    matrixAuthorWant(matrixPersonWriters)},
	{tool: "dispatch_delete_comment", state: "broker-sessions-comment",
		targets: map[string]string{"comment": matrixBrokerSessionComment},
		want:    matrixAuthorWant(matrixBrokerSessionWriters)},
	{tool: "dispatch_delete_comment", state: "acting-sessions-comment",
		targets: map[string]string{"comment": matrixActingSessionComment},
		want:    matrixAuthorWant(matrixActingSessionWriters)},
	{tool: "dispatch_delete_comment", state: "deleted-comment",
		targets: map[string]string{"comment": matrixDeletedComment},
		want:    matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallRefused("POST_DELETED")})},
	{tool: "dispatch_delete_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_delete_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": matrixGoneAnchor})},
	{tool: "dispatch_delete_comment", state: "pending-suggestion",
		lookup: map[string]string{"comment": matrixPendingID},
		want:   matrixIssuesWant(apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_delete_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixIssuesWant(apitest.CallTaken(), matrixWithProvingSession(map[string]apitest.CallWant{"browser": apitest.CallRefused("NOT_AUTHOR")}))},
	{tool: "dispatch_delete_comment", state: "missing-comment",
		targets: map[string]string{"comment": writeMissingID},
		want:    matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_delete_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.WriteCommentPrivate},
		want:    matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_delete_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixUnreadPostWant},
	{tool: "dispatch_delete_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixReadersPostWant},

	{tool: "dispatch_resolve_comment", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_resolve_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.WriteCommentPrivate},
		want:    matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_resolve_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID},
		want:   matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_resolve_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(matrixGoneAnchor, nil)},
	{tool: "dispatch_resolve_comment", state: "resolved-on-a-closed-issue",
		targets: map[string]string{"comment": matrixResolvedOnClosed},
		want:    matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_resolve_comment", state: "accepted-suggestion",
		lookup: map[string]string{"comment": matrixAcceptedID},
		want:   matrixIssuesWant(apitest.CallRefused("ALREADY_ACTIONED"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_resolve_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixIssuesWant(apitest.CallTaken(), matrixProvingSession)},
	{tool: "dispatch_resolve_comment", state: "in-the-delegated-project",
		targets: map[string]string{"comment": apitest.ChosenID(apitest.WriteCommentPrefix, 1)},
		want:    matrixIssuesWant(apitest.CallTaken(), nil), delegated: &matrixDelegatedTaken,
		listed: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_resolve_comment", state: "missing-comment",
		targets: map[string]string{"comment": writeMissingID},
		want:    matrixIssuesWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixUnreadPostWant},
	{tool: "dispatch_resolve_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixReadersPostWant},

	{tool: "dispatch_follow", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixAskFollowWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_follow", state: "comment-in-an-asks-thread",
		targets: map[string]string{"comment": matrixAskThreadComment},
		want:    matrixAskFollowWant(apitest.CallRefused("ASK_THREAD"), nil)},
	{tool: "dispatch_follow", state: "comment-for-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixAskFollowWant(apitest.CallRefused("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_follow", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixAskFollowWant(targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixFollowPostWant},
	{tool: "dispatch_follow", state: "missing-comment",
		targets: map[string]string{"comment": writeMissingID},
		want:    matrixAskFollowWant(targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "private-comment",
		targets: map[string]string{"comment": apitest.WriteCommentPrivate},
		want:    matrixAskFollowWant(targetHidden, matrixAskPrivate)},

	{tool: "dispatch_unfollow", state: "comment-never-followed",
		targets: map[string]string{"comment": matrixDocumentComment},
		want:    matrixAskFollowWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_unfollow", state: "comment-in-an-asks-thread",
		targets: map[string]string{"comment": matrixAskThreadComment},
		want:    matrixAskFollowWant(apitest.CallRefused("ASK_THREAD"), nil)},
	{tool: "dispatch_unfollow", state: "comment-for-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixAskFollowWant(apitest.CallRefused("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_unfollow", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixAskFollowWant(targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixFollowPostWant},
	{tool: "dispatch_unfollow", state: "missing-comment",
		targets: map[string]string{"comment": writeMissingID},
		want:    matrixAskFollowWant(targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "private-comment",
		targets: map[string]string{"comment": apitest.WriteCommentPrivate},
		want:    matrixAskFollowWant(targetHidden, matrixAskPrivate)},
}

func matrixWithProvingSession(byClass map[string]apitest.CallWant) map[string]apitest.CallWant {
	merged := map[string]apitest.CallWant{}
	for class, want := range byClass {
		merged[class] = want
	}
	for class, want := range matrixProvingSession {
		merged[class] = want
	}
	return merged
}
