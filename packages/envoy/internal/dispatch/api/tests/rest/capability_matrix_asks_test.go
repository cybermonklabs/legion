//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	matrixAsks        = "MXASK"
	matrixAsksPrivate = "MXASKP"
)

const (
	matrixAskedIssue = iota + 1
	matrixAskClosedIssue
	matrixAskHolder
)

func matrixAskIssue(number int) string {
	return matrixAsks + "-" + strconv.Itoa(number)
}

const matrixAskQuoted = "A passage the matrix quotes."

const (
	matrixAskReword         = "Which wording does the matrix reword?"
	matrixAskEditActor      = "Which edit names another session?"
	matrixAskAnswered       = "Which answer did the matrix give?"
	matrixAskResolveOpen    = "Which ask does the matrix resolve?"
	matrixAskResolveActor   = "Which resolve names another session?"
	matrixAskResolveBlank   = "Which resolve gives a blank reason?"
	matrixAskRepeated       = "Which resolve does its setter repeat?"
	matrixAskReasonLeftOut  = "Which resolve leaves its reason out?"
	matrixAskFollow         = "Which ask does the session follow?"
	matrixAskFollowActor    = "Which follow names another session?"
	matrixAskFollowed       = "Which ask does the session unfollow?"
	matrixAskNotFollowed    = "Which ask does the session not follow?"
	matrixAskUnfollowActor  = "Which unfollow names another session?"
	matrixAskOnClosed       = "Which ask stands on the closed issue?"
	matrixAskOnDeleted      = "Which ask stands on the deleted document?"
	matrixAskOnPrivate      = "Which ask stands on the private project?"
	matrixAskRewordSession  = "Which question by another session does the pod reword?"
	matrixAskResolveSession = "Which question by another session does the person resolve?"
)

const matrixAskNearBound = "Near the bound: "

const matrixAskResolvedReason = "The matrix settled this elsewhere."

const (
	matrixAskResolvedThenClosed  = "Which ask did its setter resolve before its issue closed?"
	matrixAskResolvedThenDeleted = "Which ask did its setter resolve before its document went?"
)

const matrixAskBlockID = "matrix-resolved-block"

const (
	matrixAskedDocument      = "matrix-asked.md"
	matrixAskDeletedDocument = "matrix-deleted.md"
)

func matrixAskBy(question string) map[string]string {
	return map[string]string{"ask": "select id::text from asks where question = '" + question + "'"}
}

func matrixAskedArtifact(name string) map[string]string {
	return map[string]string{"artifact": "select id::text from artifacts where project_key = '" + matrixAsks + "' and issue_key is null and name = '" + name + "'"}
}

var (
	matrixAskApproval = map[string]string{"ask": "select id::text from asks where kind = 'approval' and issue_key = '" + matrixAskIssue(matrixAskHolder) + "'"}
	matrixAskBounded  = map[string]string{"ask": "select id::text from asks where question like '" + matrixAskNearBound + "%'"}
	matrixAskedSpec   = map[string]string{"artifact": "select id::text from artifacts where issue_key = '" + matrixAskIssue(matrixAskedIssue) + "' and is_primary"}
	matrixAskOfBlock  = map[string]string{"ask": "select id::text from asks where block_id = '" + matrixAskBlockID + "'"}
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "asks",
	private: matrixAsksPrivate,
	public:  matrixAsks,
	fill:    fillCapabilityMatrixAsks,
	cases:   capabilityMatrixAsksCases,
	tests:   []func(*testing.T){TestCapabilityMatrixAsks1, TestCapabilityMatrixAsks2, TestCapabilityMatrixAsks3, TestCapabilityMatrixAsks4},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks1,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks2,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks3,
	},
})

func TestCapabilityMatrixAsks1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks4(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityAskEditsAndClosesKeepTheRecordedActor(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	family := capabilityMatrixFamilies["asks"]
	for _, writer := range []struct {
		class string
		want  model.Actor
	}{
		{"person-pod", model.Actor{Kind: "session", ID: apitest.BrokerTestSession}},
		{"person-broker", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}},
	} {
		t.Run(writer.class, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, family, writer.class)
			askID := func(question string) string {
				t.Helper()
				var id string
				if err := rig.Check.Database.Pool.QueryRow(t.Context(), `select id::text from asks where question = $1`, question).Scan(&id); err != nil {
					t.Fatalf("read the ask %q: %v", question, err)
				}
				return id
			}
			requireActor := func(what string, actor model.Actor) {
				t.Helper()
				if actor.Kind != writer.want.Kind || actor.ID != writer.want.ID {
					t.Errorf("%s names %s:%s, want %s:%s", what, actor.Kind, actor.ID, writer.want.Kind, writer.want.ID)
				}
				if writer.want.Kind == "user" && (actor.Act == nil || actor.Act.Session != apitest.BrokerTestSession) {
					t.Errorf("%s has acting session %+v, want %s", what, actor.Act, apitest.BrokerTestSession)
				}
			}
			reworded := askID(matrixAskRewordSession)
			targets := map[string]string{"ask": reworded}
			policy := map[string]any{"question": "The credential rewords another session's question."}
			step := apitest.OneStep(t, "the reword", rig.Ask(t, rig.class, "dispatch_edit_ask", targets, policy).Answer)
			if step.Verdict != "allowed" {
				t.Fatalf("the reword answered %+v, want allowed", step)
			}
			requirePairedWithCall(t, "the reword", step, rig.MakeCall(t, rig.class, "dispatch_edit_ask", callArguments(targets, policy), nil))
			requireActor("ask.edited", apitest.LatestAskEventActor(t, rig.Call.Database, reworded, "ask.edited"))

			resolved := askID(matrixAskResolveSession)
			targets = map[string]string{"ask": resolved}
			policy = map[string]any{"kind": "resolved", "reason": "The credential settles another session's question."}
			step = apitest.OneStep(t, "the close", rig.Ask(t, rig.class, "dispatch_resolve_ask", targets, policy).Answer)
			if step.Verdict != "allowed" {
				t.Fatalf("the close answered %+v, want allowed", step)
			}
			for range 2 {
				requirePairedWithCall(t, "the close and its repeat", step, rig.MakeCall(t, rig.class, "dispatch_resolve_ask", callArguments(targets, policy), nil))
			}
			requireActor("the stored resolution", apitest.StoredAskResolution(t, rig.Call.Database, resolved).Actor)
			requireActor("ask.resolved", apitest.LatestAskEventActor(t, rig.Call.Database, resolved, "ask.resolved"))
			asClass := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rig.Call.Handler.ServeHTTP(w, rig.class.Request(t, r.Method, r.URL.RequestURI(), nil))
			})
			if count := apitest.AskEventCounts(t, asClass, matrixAskIssue(matrixAskHolder), resolved)["ask.resolved"]; count != 1 {
				t.Errorf("the repeated close stored %d ask.resolved events, want one", count)
			}
		})
	}
	t.Run("a-hidden-v1-ask-is-read-before-person-promotion", func(t *testing.T) {
		rig := newCapabilityMatrixRig(t, family, "person-broker")
		var id string
		if err := rig.Call.Database.Pool.QueryRow(t.Context(), `select id::text from asks where question = $1`, matrixAskOnPrivate).Scan(&id); err != nil {
			t.Fatal(err)
		}
		close := func(id string) *httptest.ResponseRecorder {
			return rig.Call.Serve(rig.class.Request(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
				map[string]any{"kind": "resolved", "reason": "A hidden question cannot be closed."}))
		}
		hidden, missing := close(id), close(capabilityMissingID)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("the hidden ask answered %d %s and the missing ask %d %s, want the same 404",
				hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
		apitest.RequireAskState(t, rig.Call.Database, "after the hidden close", id, "open")
	})
}

func fillCapabilityMatrixAsks(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixAsks, matrixAsksPrivate} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for number, issue := range []map[string]any{
		matrixAskedIssue:     {"title": "The issue the matrix opens asks on", "spec": "# Asked\n\n" + matrixAskQuoted + "\n"},
		matrixAskClosedIssue: {"title": "The issue the matrix closes over an ask"},
		matrixAskHolder:      {"title": "The issue whose asks the matrix edits, resolves and follows"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixAsks, true
		if created := apitest.CreatedIssue(t, "file "+matrixAskIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixAskIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixAskIssue(number))
		}
	}
	privateIssue := apitest.CreatedIssue(t, "file the private issue", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixAsksPrivate, "title": "The private issue an ask stands on", "force": true,
	}))
	open := func(path, question string) string {
		t.Helper()
		opened := fill.AsPerson(t, http.MethodPost, path, map[string]any{"question": question})
		apitest.RequireTaken(t, "open "+question, opened, http.StatusCreated)
		return apitest.DecodeBody[model.Ask](t, opened).ID
	}
	asks := map[string]string{}
	for _, question := range []string{
		matrixAskReword, matrixAskEditActor, matrixAskAnswered, matrixAskResolveOpen, matrixAskResolveActor,
		matrixAskResolveBlank, matrixAskRepeated, matrixAskReasonLeftOut, matrixAskFollow, matrixAskFollowActor,
		matrixAskFollowed, matrixAskNotFollowed, matrixAskUnfollowActor,
	} {
		asks[question] = open("/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", question)
	}
	for _, question := range []string{matrixAskRewordSession, matrixAskResolveSession} {
		opened := apitest.SessionRequest(t, fill.handler, http.MethodPost, "/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", map[string]any{
			"question": question, "actor": map[string]any{"kind": "session", "id": "matrix-question-author"},
		})
		apitest.RequireTaken(t, "open "+question+" as another session", opened, http.StatusCreated)
	}
	open("/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue)+"/asks", matrixAskOnClosed)
	open("/api/v1/issues/"+privateIssue.Key+"/asks", matrixAskOnPrivate)
	resolveFirst := func(id string) {
		t.Helper()
		apitest.RequireTaken(t, "resolve the ask before its owner went", fill.AsPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve", map[string]any{
			"kind": "resolved", "reason": matrixAskResolvedReason,
		}), http.StatusOK)
	}
	resolveFirst(open("/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue)+"/asks", matrixAskResolvedThenClosed))
	apitest.RequireTaken(t, "open the ask near the combined wording bound", fill.AsPerson(t, http.MethodPost, "/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", map[string]any{
		"question": matrixAskNearBound,
		"options": []map[string]string{{
			"label": "Keep", "description": strings.Repeat("w", contracts.DispatchEventBodyMax-10-len(matrixAskNearBound)-len("Keep")),
		}},
	}), http.StatusCreated)
	apitest.RequireTaken(t, "answer "+matrixAskAnswered, fill.AsPerson(t, http.MethodPost, "/api/v1/asks/"+asks[matrixAskAnswered]+"/answer", map[string]any{
		"text": "The matrix answers it.", "expected_edited_at": nil,
	}), http.StatusOK)
	for _, question := range []string{matrixAskRepeated, matrixAskReasonLeftOut} {
		apitest.RequireTaken(t, "resolve "+question, fill.AsPerson(t, http.MethodPost, "/api/v1/asks/"+asks[question]+"/resolve", map[string]any{
			"kind": "resolved", "reason": matrixAskResolvedReason,
		}), http.StatusOK)
	}
	apitest.RequireTaken(t, "follow "+matrixAskFollowed, fill.AsPerson(t, http.MethodPut, "/api/v1/asks/"+asks[matrixAskFollowed]+"/followers/"+apitest.BrokerTestSession, nil), http.StatusNoContent)
	approved := testserver.CreateIssueDocument(t, fill.handler, matrixAskIssue(matrixAskHolder), "matrix-approval.md", "# Approval\n\nA passage the person approves.\n")
	apitest.RequestApproval(t, fill.handler, approved.ID)
	testserver.CreateProjectDocument(t, fill.handler, matrixAsks, matrixAskedDocument, "# Asked\n\nA document the matrix asks on.\n")
	deleted := testserver.CreateProjectDocument(t, fill.handler, matrixAsks, matrixAskDeletedDocument, "# Deleted\n\nA document an earlier build deleted.\n")
	open("/api/v1/artifacts/"+deleted.ID+"/asks", matrixAskOnDeleted)
	resolveFirst(open("/api/v1/artifacts/"+deleted.ID+"/asks", matrixAskResolvedThenDeleted))
	apitest.MarkDeleted(t, fill.database, deleted.ID, 1)
	var holderSpec string
	if err := fill.database.Pool.QueryRow(fill.ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, matrixAskIssue(matrixAskHolder)).Scan(&holderSpec); err != nil {
		return err
	}
	apitest.RequireTaken(t, "write the block ask", fill.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+holderSpec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + matrixAskBlockID + "}\nWhich block ask does the matrix resolve?\n\n- Yes: Settled\n- No: Open\n:::\n"}},
	}), http.StatusOK)
	testwait.Until(t, "the settlement to index the matrix's block ask", func() (int, bool) {
		var indexed int
		err := fill.database.Pool.QueryRow(fill.ctx, `select count(*) from asks where block_id = $1`, matrixAskBlockID).Scan(&indexed)
		return indexed, err == nil && indexed == 1
	})
	apitest.RequireTaken(t, "close "+matrixAskIssue(matrixAskClosedIssue), fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue), map[string]any{"status": "done"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, apitest.BrokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixAsksCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("the lookup of %s/%s's %s: %w", each.tool, each.state, name, err)
			}
		}
	}
	return nil
}

func matrixAskFollowWant(writer apitest.MatrixWant, byClass map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	want := matrixIssuesWant(writer, byClass)
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if class.Session == "" {
			return wantGap("ROUTE_NOT_CHOSEN")
		}
		return want(class)
	}
}

var (
	matrixFollowDottedSession = capabilityMatrixCase{tool: "dispatch_follow", state: "session-of-no-literal-token",
		lookup: matrixAskBy(matrixAskFollow), want: matrixAskFollowWant(apitest.WantDenied("FOLLOWER_INPUT"), nil)}
	matrixUnfollowBlankSession = capabilityMatrixCase{tool: "dispatch_unfollow", state: "session-blank-once-trimmed",
		lookup: matrixAskBy(matrixAskFollowed), want: matrixAskFollowWant(apitest.WantDenied("FOLLOWER_INPUT"), nil)}
)

func TestCapabilityFollowerSessionIsJudgedAsItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	for _, each := range []struct {
		session string
		state   capabilityMatrixCase
	}{{"ses_matrix.dotted", matrixFollowDottedSession}, {" ", matrixUnfollowBlankSession}} {
		t.Run(each.state.state, func(t *testing.T) {
			t.Parallel()
			matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "person-broker")
			caller := testserver.NewBrokerCaller(t)
			answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
			answer.Session = each.session
			for _, twin := range []*testserver.BrokerTokenRig{matrix.Check, matrix.Call} {
				twin.Broker.Says("odd-session", answer)
			}
			matrix.class = apitest.CredentialClass{Name: "odd-session", Session: each.session, Request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.Presenting(t, method, path, "odd-session", body)
			}}
			matrix.Run(t, each.state)
		})
	}
}

var matrixAskNotAuthor = map[string]apitest.MatrixWant{
	"project-scoped": apitest.WantDenied("NOT_AUTHOR"), "shared-agent": apitest.WantDenied("NOT_AUTHOR"), "service-token": apitest.WantDenied("NOT_AUTHOR"),
}

var matrixAskPodDecision = apitest.WantDenied("PERSON_POD_TOKEN")

var matrixAskOtherSession = map[string]apitest.MatrixWant{
	"person-broker": apitest.WantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": apitest.WantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in":  apitest.WantDenied("ACTOR_SESSION_MISMATCH"),
	"shared-agent": apitest.WantDenied("NOT_AUTHOR"), "service-token": apitest.WantDenied("NOT_AUTHOR"),
}

var matrixAskPrivate = map[string]apitest.MatrixWant{
	"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE"),
}

var capabilityMatrixAsksCases = []capabilityMatrixCase{
	{tool: "dispatch_ask", state: "open",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Which way does the matrix go?"},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_ask", state: "question-at-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("x", 998) + "\U0001F600"},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_ask", state: "question-past-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("x", 999) + "\U0001F600"},
		want:       matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil),
		restricted: matrixBodyBeforeTheTarget("CAP_EXCEEDED")},
	{tool: "dispatch_ask", state: "raw-question-past-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("\r\n", 500) + "x"},
		want:       matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil),
		restricted: matrixBodyBeforeTheTarget("CAP_EXCEEDED")},
	{tool: "dispatch_ask", state: "options-past-the-wording-bound",
		targets:    map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:     map[string]any{"options": []any{map[string]any{"label": "This way", "description": strings.Repeat("x", 32000)}}},
		added:      map[string]any{"question": "Which way, in many words?"},
		want:       matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil),
		restricted: matrixBodyBeforeTheTarget("CAP_EXCEEDED")},
	{tool: "dispatch_ask", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskClosedIssue)}, policy: map[string]any{"question": "Does a closed issue take a question?"},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_ask", state: "anchor-of-an-empty-quote",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Which passage is this?", "anchor": map[string]any{"artifact": "spec", "quote": ""}},
		want:    matrixIssuesWant(apitest.WantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_ask", state: "anchored",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Does this passage hold?", "anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want:    matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-the-anchored-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Does the spec's passage hold?", "artifact": "spec",
			"anchor": map[string]any{"artifact": "matrix-no-such-document", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-no-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Which document holds this passage?", "artifact": "matrix-no-such-document",
			"anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(wantTargetNotReadable(), nil)},
	{tool: "dispatch_ask", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Who asks this?", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_ask", state: "on-a-project-document",
		lookup: matrixAskedArtifact(matrixAskedDocument), policy: map[string]any{"question": "Which way does the document go?"},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_ask", state: "anchor-of-another-document",
		lookup: matrixAskedArtifact(matrixAskedDocument),
		policy: map[string]any{"question": "Which passage of the other document?", "anchor": map[string]any{"artifact": "matrix-another-document", "quote": "A passage"}},
		want:   matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "on-an-issue-document",
		lookup: matrixAskedSpec, policy: map[string]any{"question": "Which way does the issue's spec go?"},
		want: matrixIssuesWant(wantOwnerAtCall("ARTIFACT_LINKED"), nil)},
	{tool: "dispatch_ask", state: "on-a-deleted-document",
		lookup: matrixAskedArtifact(matrixAskDeletedDocument), policy: map[string]any{"question": "Does a deleted document take a question?"},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_ask", state: "on-a-private-project",
		targets: map[string]string{"issue": matrixAsksPrivate + "-1"}, policy: map[string]any{"question": "Which way does the private work go?"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate), unseen: &matrixUnseenTarget},

	{tool: "dispatch_edit_ask", state: "reword",
		lookup: matrixAskBy(matrixAskReword), policy: map[string]any{"question": "Which wording did the matrix reword?"},
		want: matrixIssuesWant(apitest.WantAllowed(), matrixAskNotAuthor)},
	{tool: "dispatch_edit_ask", state: "another-sessions-question",
		lookup: matrixAskBy(matrixAskRewordSession), policy: map[string]any{"question": "The pod reworded another session's question."},
		want: matrixIssuesWant(apitest.WantAllowed(), matrixAskNotAuthor)},
	{tool: "dispatch_edit_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskEditActor), policy: map[string]any{"urgency": "high", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixAskOtherSession)},
	{tool: "dispatch_edit_ask", state: "answered",
		lookup: matrixAskBy(matrixAskAnswered), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(apitest.WantDenied("ASK_NOT_OPEN"), nil)},
	{tool: "dispatch_edit_ask", state: "approval-request",
		lookup: matrixAskApproval, policy: map[string]any{"question": "Approve this other text?"},
		want: matrixIssuesWant(apitest.WantDenied("ASK_KIND_FIXED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_edit_ask", state: "wording-past-the-bound",
		lookup: matrixAskBounded, policy: map[string]any{"options": []any{map[string]any{
			"label": "Keep", "description": strings.Repeat("w", contracts.DispatchEventBodyMax+1-len(matrixAskNearBound)-len("Keep")),
		}}},
		want: matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), matrixAskNotAuthor)},

	{tool: "dispatch_edit_ask", state: "question-of-a-block-ask",
		lookup: matrixAskOfBlock, policy: map[string]any{"question": "Which block ask did the matrix reword?"},
		want: matrixIssuesWant(apitest.WantRuleAtCallAnswering("ASK_BLOCK_TEXT", http.StatusOK), matrixAskNotAuthor)},
	{tool: "dispatch_resolve_ask", state: "another-reason-left-out-on-a-closed-issue",
		lookup: matrixAskBy(matrixAskResolvedThenClosed), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), map[string]apitest.MatrixWant{
			"browser": apitest.WantRuleAtCall("ISSUE_CLOSED"), "person-broker": apitest.WantRuleAtCall("ISSUE_CLOSED"),
			"box-sign-in": apitest.WantRuleAtCall("ISSUE_CLOSED"), "writing-personal": apitest.WantRuleAtCall("ISSUE_CLOSED"),
		}), pod: new(apitest.WantDenied("ISSUE_CLOSED"))},
	{tool: "dispatch_resolve_ask", state: "another-reason-left-out-on-a-deleted-document",
		lookup: matrixAskBy(matrixAskResolvedThenDeleted), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), map[string]apitest.MatrixWant{
			"browser": apitest.WantRuleAtCall("ARTIFACT_DELETED"), "person-broker": apitest.WantRuleAtCall("ARTIFACT_DELETED"),
			"box-sign-in": apitest.WantRuleAtCall("ARTIFACT_DELETED"), "writing-personal": apitest.WantRuleAtCall("ARTIFACT_DELETED"),
		}), pod: new(apitest.WantDenied("ARTIFACT_DELETED"))},

	{tool: "dispatch_resolve_ask", state: "same-reason-left-out-on-a-closed-issue",
		lookup: matrixAskBy(matrixAskResolvedThenClosed), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": matrixAskResolvedReason},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), map[string]apitest.MatrixWant{
			"browser": apitest.WantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK), "person-broker": apitest.WantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK),
			"box-sign-in": apitest.WantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK), "writing-personal": apitest.WantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK),
		}), pod: new(apitest.WantDenied("ISSUE_CLOSED"))},
	{tool: "dispatch_resolve_ask", state: "same-reason-left-out-on-a-deleted-document",
		lookup: matrixAskBy(matrixAskResolvedThenDeleted), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": matrixAskResolvedReason},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), map[string]apitest.MatrixWant{
			"browser": apitest.WantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK), "person-broker": apitest.WantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK),
			"box-sign-in": apitest.WantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK), "writing-personal": apitest.WantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK),
		}), pod: new(apitest.WantDenied("ARTIFACT_DELETED"))},

	{tool: "dispatch_resolve_ask", state: "open",
		lookup: matrixAskBy(matrixAskResolveOpen), policy: map[string]any{"kind": "resolved", "reason": "The matrix settled it."},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_resolve_ask", state: "another-sessions-question",
		lookup: matrixAskBy(matrixAskResolveSession), policy: map[string]any{"kind": "resolved", "reason": "The person settled another session's question."},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_resolve_ask", state: "block-ask",
		lookup: matrixAskOfBlock, policy: map[string]any{"kind": "resolved", "reason": "The matrix settled the block."},
		want: matrixIssuesWant(apitest.WantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskResolveActor), policy: map[string]any{"kind": "retracted", "reason": "Asked in error.", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_resolve_ask", state: "blank-reason",
		lookup: matrixAskBy(matrixAskResolveBlank), policy: map[string]any{"kind": "resolved", "reason": "   "},
		want: matrixIssuesWant(apitest.WantDenied("INVALID_RESOLUTION"), nil)},
	{tool: "dispatch_resolve_ask", state: "setter-repeat",
		lookup: matrixAskBy(matrixAskRepeated), policy: map[string]any{"kind": "resolved", "reason": matrixAskResolvedReason},
		want: matrixIssuesWant(apitest.WantDenied("ASK_RESOLVED"), matrixPersonScoped), pod: new(apitest.WantDenied("ASK_RESOLVED"))},
	{tool: "dispatch_resolve_ask", state: "setter-reason-left-out",
		lookup: matrixAskBy(matrixAskReasonLeftOut), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(apitest.WantDenied("ASK_RESOLVED"), map[string]apitest.MatrixWant{
			"browser": apitest.WantRuleAtCall("ASK_RESOLVED"), "person-broker": apitest.WantRuleAtCall("ASK_RESOLVED"),
			"box-sign-in": apitest.WantRuleAtCall("ASK_RESOLVED"), "writing-personal": apitest.WantRuleAtCall("ASK_RESOLVED"),
		}), pod: new(apitest.WantDenied("ASK_RESOLVED"))},
	{tool: "dispatch_resolve_ask", state: "approval-request-of-another-session",
		lookup: matrixAskApproval, policy: map[string]any{"kind": "retracted", "reason": "Asked for in error."},
		want: matrixIssuesWant(apitest.WantAllowed(), matrixAskNotAuthor), pod: &matrixAskPodDecision},
	{tool: "dispatch_resolve_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"kind": "resolved", "reason": "The issue closed."},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"kind": "resolved", "reason": "The document went."},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate), policy: map[string]any{"kind": "resolved", "reason": "Settled in private."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate)},
	{tool: "dispatch_resolve_ask", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID}, policy: map[string]any{"kind": "resolved", "reason": "Settled where no ask stands."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},

	{tool: "dispatch_follow", state: "open",
		lookup: matrixAskBy(matrixAskFollow),
		want:   matrixAskFollowWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_follow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskFollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(apitest.WantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_follow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate)},

	{tool: "dispatch_unfollow", state: "followed",
		lookup: matrixAskBy(matrixAskFollowed),
		want:   matrixAskFollowWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_unfollow", state: "not-followed",
		lookup: matrixAskBy(matrixAskNotFollowed),
		want:   matrixAskFollowWant(apitest.WantDenied("FOLLOWER_NOT_FOUND"), nil)},
	{tool: "dispatch_unfollow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskUnfollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(apitest.WantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_unfollow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate)},
}
