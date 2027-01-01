//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	matrixPrivateAskID     = `select id::text from asks where issue_key = '` + apitest.CapabilityPrivateIssue + `'`
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "comments",
	private: apitest.PrivateTestProject,
	public:  matrixComments,
	fill:    fillCapabilityMatrixComments,
	cases:   capabilityMatrixCommentsCases,
	tests:   []func(*testing.T){TestCapabilityMatrixComments1, TestCapabilityMatrixComments2, TestCapabilityMatrixComments3},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments1,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments2,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments3,
	},
})

func TestCapabilityMatrixComments1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestCapabilityMatrixComments2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestCapabilityMatrixComments3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestACheckJudgesAStateACommentHoldsAlreadyAsItsCallDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["comments"], "browser")
	accepted := rig.RowID(t, matrixAcceptedID)
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "another person resolved the accepted suggestion's thread since",
			`update comments set resolved_by = '{"kind":"user","id":"matrix-resolver"}' where id = $1`, accepted)
	}
	route := testserver.TableRoute(t, "PUT /api/v2/comments/{id}/state")
	for _, row := range []struct {
		name, id, state string
		want            apitest.MatrixWant
	}{
		{"open on a reply that is open", rig.RowID(t, matrixAnchoredReplyID), "open", apitest.WantDenied("INVALID_COMMENT")},
		{"open on an open comment of an ask's thread", matrixAskThreadComment, "open", apitest.WantDenied("INVALID_COMMENT")},
		{"open on an open root", matrixOpenComment, "open", apitest.WantAllowed()},
		{"accepted from the person who accepted it", accepted, "accepted", apitest.WantAllowed()},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"state": row.state})
			if err != nil {
				t.Fatal(err)
			}
			step := *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{
				Route: &route, Path: strings.Replace(route.Pattern, "{id}", row.id, 1), Values: core.StepPathForTest{"id": row.id}, Body: body,
			})
			advice := testserver.DirectStepAdvice(t, rig.Check, rig.class, step)
			if advice.Step.Verdict != row.want.Verdict || advice.Step.Code != row.want.Code {
				t.Errorf("the check answered %+v, want %s", *advice.Step, row.want)
			}
			requireAdviceMatchesCall(t, row.name, advice, testserver.ServeRawPairCall(t, rig.Call, rig.class, step))
		})
	}
}

func TestADirectPostIsJudgedAsItsWritesWhileNoProjectIsPrivate(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	family := capabilityMatrixFamilies["comments"]
	rig := newCapabilityMatrixRig(t, family, "browser")
	leaveNoPrivateProject(t, rig.CapabilityRig)
	for _, class := range rig.Classes {
		t.Run(class.Name, func(t *testing.T) {
			for _, each := range family.cases {
				if post := each.targets["comment"]; post == matrixUnreadPost || post == matrixReadersPost {
					each.want = matrixReadersPostWant
					if strings.HasSuffix(each.tool, "follow") {
						each.want = matrixFollowPostWant
					}
					capabilityMatrixRig{CapabilityRig: rig.CapabilityRig, class: class}.Run(t, each)
				}
			}
		})
	}
}

func TestTheCheckOfACommentThatMentionsASessionAsksNoListener(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	listener, heard := apitest.NewMentionListener(t)
	lookups := func() int {
		heard.Mu.Lock()
		defer heard.Mu.Unlock()
		return heard.LookupsAnswered
	}
	issuer := apitest.NewServiceTokenIssuer(t)
	check, call := testserver.CapabilityTwins(t, fixture, testserver.TestServerOptions{Oidc: issuer.Verifier(t), EnvoyURL: listener.URL})
	cut := asof.CutAt(apitest.DatabaseClock(t, check.Database).Add(-time.Hour))
	rig := testserver.CapabilityRig{Check: check, Call: call, Classes: testserver.CredentialClasses(t, issuer, cut, check, call)}
	writer := rig.Class(t, "person-broker")
	targets := map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}
	policy := map[string]any{"body": "[planner](dispatch://agent/s1) please look."}
	step := apitest.OneStep(t, "a comment that mentions a session", rig.Ask(t, writer, "dispatch_comment", targets, policy).Answer)
	if answered := lookups(); answered != 0 {
		t.Errorf("the check of a comment that mentions a session made %d listener lookups, want none", answered)
	}
	if step.Verdict != "allowed" {
		t.Errorf("a comment that mentions a session answered %+v, want allowed", step)
	}
	written := rig.MakeCall(t, writer, "dispatch_comment", callArguments(targets, policy), nil)
	requirePairedWithCall(t, "a comment that mentions a session", step, written)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(written.Body), &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the created comment's id from %s: %v", written.Body, err)
	}
	testserver.AwaitIntentsSettled(t, call.Database, comment.ID)
	if lookups() == 0 {
		t.Error("the relay of the comment's mention made no listener lookup")
	}
}

// requireReplyOnEachRoute holds the answer about a reply that names only its comment, which the check
// has not read, to one step on the route of an issue and one on that of a document, each as want.
func requireReplyOnEachRoute(t *testing.T, what string, answer apitest.CapabilityAnswerForTest, want apitest.CapabilityStepForTest) {
	t.Helper()
	want.Method = http.MethodPost
	onIssue, onDocument := want, want
	onIssue.Route, onDocument.Route = "/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}/comments"
	if answer.Decision != want.Verdict || len(answer.Gaps) != 0 || !slices.Equal(answer.Steps, []apitest.CapabilityStepForTest{onIssue, onDocument}) {
		t.Errorf("%s answered %+v, want %s with no gap and the steps %+v and %+v", what, answer, want.Verdict, onIssue, onDocument)
	}
}

func TestAReplyIsJudgedOnItsNamedOwner(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["comments"], "project-scoped")
	rig, scoped := matrix.CapabilityRig, matrix.class
	replies := []string{apitest.CapabilityPrivateComment, capabilityMissingID}
	rig.RequireRowsHeld(t, "a reply to a private comment", apitest.CapabilityPrivateComment)
	body := map[string]any{"body": "A reply the client writes only into its call."}

	t.Run("on an issue the caller writes", func(t *testing.T) {
		var steps []apitest.CapabilityStepForTest
		for _, replyTo := range replies {
			targets, policy := map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, map[string]any{"reply_to": replyTo}
			step := apitest.OneStep(t, "a reply to "+replyTo, rig.Ask(t, scoped, "dispatch_comment", targets, policy).Answer)
			arguments := callArguments(targets, policy)
			arguments["body"] = body["body"]
			call := rig.MakeCall(t, scoped, "dispatch_comment", arguments, nil)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal([]byte(call.Body), &refusal)
			if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "denied" || step.Code != "INVALID_COMMENT" ||
				call.Status != http.StatusBadRequest || call.Code != "INVALID_COMMENT" || step.Message != refusal.Error {
				t.Errorf("a reply to %s answered %+v and its call %d %s, want POST /api/v2/issues/{key}/comments denied as the call's 400 INVALID_COMMENT", replyTo, step, call.Status, call.Body)
			}
			steps = append(steps, step)
		}
		if steps[0] != steps[1] {
			t.Errorf("the reply to the private comment answered %+v and the reply to a missing one %+v, want the same", steps[0], steps[1])
		}
	})

	t.Run("naming only reply_to", func(t *testing.T) {
		reader := rig.Class(t, "read-only-broker")
		refused := rig.MakeCall(t, reader, "dispatch_comment", map[string]any{"issue": matrixCommentsIssue(matrixCommentedIssue), "body": body["body"]}, nil)
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal([]byte(refused.Body), &refusal); err != nil {
			t.Fatalf("a reader's comment answered %d %s, which is no refusal: %v", refused.Status, refused.Body, err)
		}
		for _, row := range []struct {
			class     apitest.CredentialClass
			want      apitest.CapabilityStepForTest
			looksItUp bool
		}{
			{scoped, apitest.CapabilityStepForTest{Verdict: "at-call", Reason: "TARGET_NOT_READABLE"}, true},
			{reader, apitest.CapabilityStepForTest{Verdict: "denied", Code: "READ_ONLY_TOKEN", Message: refusal.Error}, false},
		} {
			t.Run(row.class.Name, func(t *testing.T) {
				var answers, reads []string
				for _, replyTo := range replies {
					trace := &apitest.RequestTrace{}
					request := row.class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, apitest.CapabilityRequest(row.class, "dispatch_comment", nil, map[string]any{"reply_to": replyTo}))
					response := rig.Check.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
					if response.Code != http.StatusOK {
						t.Fatalf("the check of a reply naming only %s answered %d %s, want 200", replyTo, response.Code, response.Body)
					}
					apitest.RequireNoStandIn(t, response)
					requireReplyOnEachRoute(t, "a reply naming only "+replyTo, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response), row.want)
					lookedUp := slices.ContainsFunc(trace.Read(), func(statement apitest.RequestTraceStatement) bool {
						return strings.Contains(strings.ToLower(statement.Sql), "from comments")
					})
					if lookedUp != row.looksItUp {
						t.Errorf("the check of a reply naming only %s reads the comment: %t, want %t", replyTo, lookedUp, row.looksItUp)
					}
					answers = append(answers, response.Body.String())
					read := rig.Call.Serve(row.class.Request(t, http.MethodGet, "/api/v1/comments/"+replyTo, nil))
					if read.Code != http.StatusNotFound {
						t.Errorf("the command's read of the comment %s answered %d %s, want 404", replyTo, read.Code, read.Body)
					}
					reads = append(reads, read.Body.String())
				}
				if answers[0] != answers[1] || reads[0] != reads[1] {
					t.Errorf("the reply naming only the private comment answered %s, and the command's read %s; the one naming a missing comment %s and %s: want the same bytes",
						answers[0], reads[0], answers[1], reads[1])
				}
				for _, told := range []string{apitest.CapabilityPrivateIssue, apitest.PrivateTestProject, "Private work"} {
					if strings.Contains(answers[0], told) {
						t.Errorf("the answer about a reply naming only the private comment tells %q: %s", told, answers[0])
					}
				}
			})
		}
	})

	t.Run("on the private project's issue", func(t *testing.T) {
		var steps []apitest.CapabilityStepForTest
		for _, replyTo := range replies {
			targets, policy := map[string]string{"issue": apitest.CapabilityPrivateIssue}, map[string]any{"reply_to": replyTo}
			step := apitest.OneStep(t, "a reply to "+replyTo+" on the private issue", rig.Ask(t, scoped, "dispatch_comment", targets, policy).Answer)
			arguments := callArguments(targets, policy)
			arguments["body"] = body["body"]
			call := rig.MakeCall(t, scoped, "dispatch_comment", arguments, nil)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal([]byte(call.Body), &refusal)
			if step.Verdict != "denied" || step.Code != "PROJECT_SCOPE" || call.Status != http.StatusForbidden || call.Code != "PROJECT_SCOPE" || step.Message != refusal.Error {
				t.Errorf("a reply to %s on the private issue answered %+v and its call %d %s, want both 403 PROJECT_SCOPE with the call's message", replyTo, step, call.Status, call.Body)
			}
			steps = append(steps, step)
		}
		if steps[0] != steps[1] {
			t.Errorf("on the private issue the reply to its comment answered %+v and the reply to a missing one %+v, want the same", steps[0], steps[1])
		}
	})

	t.Run("routes", func(t *testing.T) {
		writer := rig.Class(t, "person-broker")
		var document string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), matrixProjectDocumentID).Scan(&document); err != nil {
			t.Fatalf("read the project document's id: %v", err)
		}
		for _, row := range []struct {
			what, route, target string
			targets             map[string]string
			replyTo             string
		}{
			{"a reply on the project document", "/api/v2/artifacts/{id}/comments", document,
				map[string]string{"artifact": document}, matrixDocumentComment},
			{"a reply on an issue", "/api/v2/issues/{key}/comments", matrixCommentsIssue(matrixCommentedIssue),
				map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, matrixPersonsComment},
		} {
			policy := map[string]any{"reply_to": row.replyTo}
			step := apitest.OneStep(t, row.what, rig.Ask(t, writer, "dispatch_comment", row.targets, policy).Answer)
			if step.Method != http.MethodPost || step.Route != row.route || !strings.Contains(step.Path, row.target) || step.Verdict != "allowed" {
				t.Errorf("%s answered %+v, want POST %s on %s, allowed", row.what, step, row.route, row.target)
			}
			arguments := callArguments(row.targets, policy)
			arguments["body"] = body["body"]
			requirePairedWithCall(t, row.what, step, rig.MakeCall(t, writer, "dispatch_comment", arguments, nil))
		}
	})
}

func fillCapabilityMatrixComments(t *testing.T, fill capabilityMatrixFill) error {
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
		{matrixActingSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(apitest.CapabilityActingSession), "A comment the acting session wrote."},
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
		{matrixGoneAnchorComment, capabilityMissingID, "A comment anchored to a document no row holds.", false, false},
		{matrixGoneAnchorRoot, capabilityMissingID, "A resolved root anchored to a document no row holds.", false, true},
		{matrixResolvedAnchoredRoot, issueDocument, "A resolved root anchored to the anchors' document.", false, true},
		{matrixDocumentAnchoredRoot, projectDocument, "A resolved root of the project document anchored to it.", true, true},
		{matrixDocumentGoneRoot, capabilityMissingID, "A resolved root of the project document anchored to a document no row holds.", true, true},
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
	for _, each := range capabilityMatrixCommentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

func matrixAuthorWant(author []string) func(apitest.CredentialClass) apitest.MatrixWant {
	byClass := map[string]apitest.MatrixWant{}
	for _, class := range author {
		byClass[class] = apitest.WantAllowed()
	}
	return matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), byClass)
}

var (
	matrixPersonWriters        = []string{"browser"}
	matrixBrokerSessionWriters = []string{"person-broker", "project-scoped", "box-sign-in"}
	matrixActingSessionWriters = []string{"writing-personal", "shared-agent", "service-token"}
)

var matrixPersonRouteGate = map[string]apitest.MatrixWant{
	"read-only-broker":   apitest.WantDenied("READ_ONLY_TOKEN"),
	"cut":                apitest.WantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": apitest.WantDenied("READ_ONLY_TOKEN"),
	"results-only":       apitest.WantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       apitest.WantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
	"project-scoped":     apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
	"shared-agent":       apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
	"service-token":      apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
}

func matrixDirectPostWant(writer apitest.MatrixWant, byClass map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if gate, gated := matrixPersonRouteGate[class.Name]; gated {
			return gate
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

var matrixWithheldBody = map[string]any{"body": "The prose the client never sends to a check."}

var matrixGoneAnchorAtCall = apitest.WantRuleAtCallAnswering("NOT_FOUND", http.StatusNotFound)

var (
	matrixUnreadPostWant = matrixIssuesWant(wantTargetHidden(),
		map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})
	matrixReadersPostWant = matrixIssuesWant(apitest.WantDenied("NOT_AN_ISSUE_MESSAGE"),
		map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})
	matrixFollowPostWant = matrixAskFollowWant(apitest.WantDenied("NOT_AN_ISSUE_MESSAGE"), matrixUnreadableTarget)
)

var capabilityMatrixCommentsCases = []capabilityMatrixCase{
	{tool: "dispatch_comment", state: "on-an-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "with-its-body",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"body": "A comment the check reads whole."},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-owners-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": apitest.CapabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "not-a-comment-id"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "urn:uuid:" + matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": `"` + matrixPersonsComment + `"`}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-braces",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "{" + matrixPersonsComment + "}"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-a-deleted-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixDeletedComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("POST_DELETED"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"reply_to": matrixAnchoredID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"reply_to": matrixResolvedAnchoredRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(apitest.WantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-whose-anchored-document-is-gone",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"reply_to": matrixGoneAnchorRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"reply_to": matrixDocumentAnchoredRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(apitest.WantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-of-the-project-document-whose-anchored-document-is-gone",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"reply_to": matrixDocumentGoneRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_comment", state: "turn-outside-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantRuleAtCall("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "turn-on-a-reply-to-a-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixPersonsComment, "turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixIssuesWant(apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil)},
	{tool: "dispatch_comment", state: "missing-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(999)}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetNotReadable(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "missing-project-document",
		targets: map[string]string{"artifact": capabilityMissingID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetNotReadable(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"actor": matrixOtherSession}, withheld: matrixWithheldBody,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_comment", state: "project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "issue-document",
		lookup: map[string]string{"artifact": matrixIssueDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantOwnerAtCall("ARTIFACT_LINKED"), nil), delegated: new(wantOwnerAtCall("DELEGATION_ONLY_TOKEN"))},
	{tool: "dispatch_comment", state: "deleted-project-document",
		lookup: map[string]string{"artifact": matrixDeletedDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-quote",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"quote": "Matrix anchors"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_comment", state: "anchored-on-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"quote": "A note the matrix comments on."}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-deleted-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixDeletedAnchorsID},
		policy: map[string]any{"quote": "A sentence of a deleted document."}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "a-quote-with-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"quote": "Matrix anchors"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantRuleAtCall("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"quote": "Matrix anchors", "artifact": "matrix-no-such-document"},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantTargetNotReadable(), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixAskID},
		policy: map[string]any{"turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-issues-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to_ask": "not-an-ask-id"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("ASK_ID_INPUT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-its-id-in-quotes",
		targets:  map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)},
		lookup:   map[string]string{"reply_to_ask": `select '"' || id || '"' from (` + matrixAskID + `) asked`},
		withheld: matrixWithheldBody, want: matrixIssuesWant(apitest.WantDenied("ASK_ID_INPUT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantAllowed(), nil), delegated: &matrixDelegatedAllowed},
	{tool: "dispatch_comment", state: "in-the-delegated-project-naming-a-session",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, policy: map[string]any{"body": "[planner](dispatch://agent/s1) please look."},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-replying-to-another-projects-comment",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, policy: map[string]any{"reply_to": apitest.CapabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-answering-another-projects-ask",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-quoting-no-document",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, policy: map[string]any{"quote": "A sentence no document of the issue holds."},
		withheld: matrixWithheldBody, want: matrixIssuesWant(apitest.WantRuleAtCall("INVALID_ANCHOR"), nil), delegated: new(apitest.WantRuleAtCall("DELEGATION_ONLY_TOKEN"))},

	{tool: "dispatch_comment", state: "direct-post", traced: true,
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw"}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "direct-reply-in-a-private-conversation",
		targets: map[string]string{"session": matrixUnreadSession}, policy: map[string]any{"delivery": "btw", "reply_to": matrixUnreadPost}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-outside-its-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "reply_to": matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-to-a-private-projects-agent-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "reply_to": matrixPrivateAgentsPost}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantDenied("INVALID_COMMENT"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()})},
	{tool: "dispatch_comment", state: "direct-reply-to-an-id-as-a-urn",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "reply_to": "urn:uuid:" + matrixReadersPost}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-reply-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "reply_to": matrixReadersPost}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_comment", state: "direct-reply-to-a-missing-post",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "reply_to": capabilityMissingID}, withheld: matrixWithheldBody,
		want: matrixDirectPostWant(apitest.WantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "direct-post-holding-an-ask-block",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "body": apitest.TheDecisionBlock},
		want: matrixDirectPostWant(apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_suggest", state: "a-quote-of-the-issues-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"quote": matrixPendingQuote, "replace_with": "A sentence the matrix suggests."},
		want:   matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "a-quote-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID},
		policy: map[string]any{"quote": "A note the matrix comments on.", "replace_with": "A note the matrix suggests."},
		want:   matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "with-no-quote",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"replace_with": "A sentence the matrix suggests."}, withheld: map[string]any{"quote": matrixPendingQuote},
		want: matrixIssuesWant(apitest.WantRuleAtCall("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_suggest", state: "with-no-replacement-on-a-closed-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		policy:  map[string]any{"quote": "A sentence of a closed issue."}, withheld: map[string]any{"replace_with": "A sentence the matrix suggests."},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_suggest", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		policy:  map[string]any{"quote": "A sentence of a closed issue.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_suggest", state: "in-the-delegated-project",
		targets: map[string]string{"issue": apitest.CapabilityTitled},
		policy:  map[string]any{"quote": "A sentence no document of the issue holds.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(apitest.WantRuleAtCall("INVALID_ANCHOR"), nil)},

	{tool: "dispatch_edit_comment", state: "persons-comment",
		targets: map[string]string{"comment": matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixAuthorWant(matrixPersonWriters)},
	{tool: "dispatch_edit_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.CapabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_edit_comment", state: "broker-sessions-comment",
		targets: map[string]string{"comment": matrixBrokerSessionComment}, policy: map[string]any{"body": "The broker's session rewords its comment."},
		want: matrixAuthorWant(matrixBrokerSessionWriters)},
	{tool: "dispatch_edit_comment", state: "acting-sessions-comment",
		targets: map[string]string{"comment": matrixActingSessionComment}, withheld: matrixWithheldBody,
		want: matrixAuthorWant(matrixActingSessionWriters)},
	{tool: "dispatch_edit_comment", state: "deleted-comment",
		targets: map[string]string{"comment": matrixDeletedComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantDenied("POST_DELETED")})},
	{tool: "dispatch_edit_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCall("REQUEST_TOO_LARGE")})},
	{tool: "dispatch_edit_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCall("REQUEST_TOO_LARGE")})},
	{tool: "dispatch_edit_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": matrixGoneAnchorAtCall})},
	{tool: "dispatch_edit_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"comment": matrixOpenComment}, policy: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixIssuesWant(apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil)},
	{tool: "dispatch_edit_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment}, policy: map[string]any{"actor": matrixOtherSession}, withheld: matrixWithheldBody,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixWithProvingSession(map[string]apitest.MatrixWant{"browser": apitest.WantDenied("NOT_AUTHOR")}))},
	{tool: "dispatch_edit_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_edit_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost}, withheld: matrixWithheldBody,
		want: matrixUnreadPostWant},
	{tool: "dispatch_edit_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost}, withheld: matrixWithheldBody,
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
		want:    matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantDenied("POST_DELETED")})},
	{tool: "dispatch_delete_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCall("REQUEST_TOO_LARGE")})},
	{tool: "dispatch_delete_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": matrixGoneAnchorAtCall})},
	{tool: "dispatch_delete_comment", state: "pending-suggestion",
		lookup: map[string]string{"comment": matrixPendingID},
		want:   matrixIssuesWant(apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCall("INVALID_OP")})},
	{tool: "dispatch_delete_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixWithProvingSession(map[string]apitest.MatrixWant{"browser": apitest.WantDenied("NOT_AUTHOR")}))},
	{tool: "dispatch_delete_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_delete_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.CapabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_delete_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixUnreadPostWant},
	{tool: "dispatch_delete_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixReadersPostWant},

	{tool: "dispatch_resolve_comment", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_resolve_comment", state: "private-comment",
		targets: map[string]string{"comment": apitest.CapabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(apitest.WantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID},
		want:   matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_resolve_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_resolve_comment", state: "resolved-on-a-closed-issue",
		targets: map[string]string{"comment": matrixResolvedOnClosed},
		want:    matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()})},
	{tool: "dispatch_resolve_comment", state: "accepted-suggestion",
		lookup: map[string]string{"comment": matrixAcceptedID},
		want:   matrixIssuesWant(apitest.WantDenied("ALREADY_ACTIONED"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()})},
	{tool: "dispatch_resolve_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_resolve_comment", state: "in-the-delegated-project",
		targets: map[string]string{"comment": apitest.ChosenID(apitest.CapabilityCommentPrefix, 1)},
		want:    matrixIssuesWant(apitest.WantAllowed(), nil), delegated: &matrixDelegatedAllowed},
	{tool: "dispatch_resolve_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixUnreadPostWant},
	{tool: "dispatch_resolve_comment", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixReadersPostWant},

	{tool: "dispatch_follow", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixAskFollowWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_follow", state: "comment-in-an-asks-thread",
		targets: map[string]string{"comment": matrixAskThreadComment},
		want:    matrixAskFollowWant(apitest.WantDenied("ASK_THREAD"), nil)},
	{tool: "dispatch_follow", state: "comment-for-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(apitest.WantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_follow", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixFollowPostWant},
	{tool: "dispatch_follow", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "private-comment",
		targets: map[string]string{"comment": apitest.CapabilityPrivateComment},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixAskPrivate)},

	{tool: "dispatch_unfollow", state: "comment-never-followed",
		targets: map[string]string{"comment": matrixDocumentComment},
		want:    matrixAskFollowWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_unfollow", state: "comment-in-an-asks-thread",
		targets: map[string]string{"comment": matrixAskThreadComment},
		want:    matrixAskFollowWant(apitest.WantDenied("ASK_THREAD"), nil)},
	{tool: "dispatch_unfollow", state: "comment-for-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(apitest.WantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_unfollow", state: "direct-post-its-caller-does-not-read",
		targets: map[string]string{"comment": matrixUnreadPost},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "direct-post-its-caller-reads",
		targets: map[string]string{"comment": matrixReadersPost},
		want:    matrixFollowPostWant},
	{tool: "dispatch_unfollow", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "private-comment",
		targets: map[string]string{"comment": apitest.CapabilityPrivateComment},
		want:    matrixAskFollowWant(wantTargetHidden(), matrixAskPrivate)},
}

func matrixWithProvingSession(byClass map[string]apitest.MatrixWant) map[string]apitest.MatrixWant {
	merged := map[string]apitest.MatrixWant{}
	for class, want := range byClass {
		merged[class] = want
	}
	for class, want := range matrixProvingSession {
		merged[class] = want
	}
	return merged
}
