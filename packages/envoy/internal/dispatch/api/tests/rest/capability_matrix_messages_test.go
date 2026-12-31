//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	matrixMessages        = "MXMSG"
	matrixMessagesPrivate = "MXMSGP"
)

const (
	matrixMessagedIssue = iota + 1
	matrixOtherMessagedIssue
	matrixClosedMessagedIssue
)

func matrixMessagedKey(number int) string {
	return matrixMessages + "-" + strconv.Itoa(number)
}

const (
	matrixRootMessage = iota + 1
	matrixOtherIssueMessage
	matrixWithdrawnMessage
	matrixDirectMessage
	matrixSessionMessage
	matrixActingMessage
	matrixPersonMessage
	matrixSessionDirectMessage
	matrixSessionWithdrawnMessage
	matrixPrivateMessage
	matrixMismatchMessage
	matrixStatedDirectMessage
	matrixTargetedIssueMessage
	matrixSessionConversationMessage
	matrixAnsweredWithdrawnMessage
	matrixUnansweredWithdrawnMessage
	matrixStoredAnswer
	matrixLaterBuildsPost
)

func matrixMessageID(number int) string {
	return apitest.ChosenID("e55a6e00", number)
}

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "messages",
	private: matrixMessagesPrivate,
	public:  matrixMessages,
	options: func(t *testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL}
	},
	fill:  fillCapabilityMatrixMessages,
	cases: capabilityMatrixMessagesCases,
	tests: []func(*testing.T){TestCapabilityMatrixMessages1, TestCapabilityMatrixMessages2},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfMessages,
	},
})

func TestCapabilityMatrixMessages1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	runCapabilityMatrix(t, "messages")
}

func TestCapabilityMatrixMessages2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	runCapabilityMatrix(t, "messages")
}

func TestTheChecksOfMessagesCallNoListener(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	var calls atomic.Int64
	family := capabilityMatrixFamilies["messages"]
	family.options = func(t *testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{EnvoyURL: matrixMessagesListener(t, &calls).URL}
	}
	rig := newCapabilityMatrixRig(t, family, "browser")
	for _, class := range rig.Classes {
		for _, each := range capabilityMatrixMessagesCases {
			if answered := rig.Send(t, class, apitest.CapabilityRequest(class, each.tool, each.targets, each.policy), nil); answered.Response.Code != http.StatusOK {
				t.Errorf("%s on %s as %s: the check answered %d %s, want 200", each.tool, each.state, class.Name, answered.Response.Code, answered.Response.Body)
			}
		}
	}
	if made := calls.Load(); made != 0 {
		t.Errorf("the family's checks made %d calls of the Envoy listener, want none", made)
	}
}

func matrixMessagesListener(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	serve := apitest.SessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		serve(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func fillCapabilityMatrixMessages(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixMessages, matrixMessagesPrivate} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for _, issue := range []struct{ project, title, key string }{
		{matrixMessages, "An issue the matrix posts on", matrixMessagedKey(matrixMessagedIssue)},
		{matrixMessages, "An issue whose message a reply on another issue names", matrixMessagedKey(matrixOtherMessagedIssue)},
		{matrixMessages, "A closed issue the matrix posts on", matrixMessagedKey(matrixClosedMessagedIssue)},
		{matrixMessagesPrivate, "A private issue whose message the matrix edits", matrixMessagesPrivate + "-1"},
	} {
		body := map[string]any{"project": issue.project, "title": issue.title, "force": true}
		if created := apitest.CreatedIssue(t, "file "+issue.key, fill.AsPerson(t, http.MethodPost, "/api/v1/issues", body)); created.Key != issue.key {
			return fmt.Errorf("filed %s, want %s", created.Key, issue.key)
		}
	}
	closed := matrixMessagedKey(matrixClosedMessagedIssue)
	apitest.RequireTaken(t, "close "+closed, fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}), http.StatusOK)
	person := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	session := model.Actor{Kind: "session", ID: apitest.BrokerTestSession}
	acting := model.Actor{Kind: "session", ID: apitest.CapabilityActingSession}
	posted := matrixMessagedKey(matrixMessagedIssue)
	private := matrixMessagesPrivate + "-1"
	recipient := "session:" + apitest.UnreadableRowRecipient
	ownSession := "session:" + apitest.BrokerTestSession
	for number, message := range []struct {
		issue, target *string
		author        model.Actor
		body          string
	}{
		matrixRootMessage:                {&posted, nil, person, "The message the matrix's replies answer."},
		matrixOtherIssueMessage:          {new(matrixMessagedKey(matrixOtherMessagedIssue)), nil, person, "A message of another issue."},
		matrixWithdrawnMessage:           {&posted, nil, person, "A message its author deletes."},
		matrixDirectMessage:              {nil, &recipient, person, "Where is the dashboard?"},
		matrixSessionMessage:             {&posted, nil, session, "A message the broker's session wrote."},
		matrixActingMessage:              {&posted, nil, acting, "A message the acting session wrote."},
		matrixPersonMessage:              {&posted, nil, person, "A message the person wrote."},
		matrixSessionDirectMessage:       {nil, &recipient, session, "A direct message the broker's session wrote."},
		matrixSessionWithdrawnMessage:    {&posted, nil, session, "A message the broker's session deletes."},
		matrixPrivateMessage:             {&private, nil, session, "A message of a private issue."},
		matrixMismatchMessage:            {&posted, nil, session, "A message a body naming another session asks about."},
		matrixStatedDirectMessage:        {nil, &recipient, session, "A direct message whose conversation is the person's."},
		matrixTargetedIssueMessage:       {&posted, &recipient, person, "A message of the issue sent to a session."},
		matrixSessionConversationMessage: {nil, &ownSession, person, "A direct message to the broker's session."},
		matrixAnsweredWithdrawnMessage:   {&posted, &ownSession, person, "A message that its author deletes after its answer."},
		matrixUnansweredWithdrawnMessage: {&posted, &ownSession, person, "A message that its author deletes before its answer."},
		matrixStoredAnswer:               {&posted, nil, session, "The answer of the broker's session."},
	} {
		if number == 0 {
			continue
		}
		author, err := json.Marshal(message.author)
		if err != nil {
			return err
		}
		id := matrixMessageID(number)
		insert := `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`
		switch number {
		case matrixStatedDirectMessage:
			err = writeStatedMessage(fill, id, message.author, []string{"person:" + apitest.BrokerTestPerson}, insert, id, message.issue, author, message.body, message.target)
		case matrixSessionConversationMessage:
			err = writeStatedMessage(fill, id, message.author, graphstore.ThreadParties(message.author, message.target), insert, id, message.issue, author, message.body, message.target)
		default:
			err = fill.Exec("message "+id, insert, id, message.issue, author, message.body, message.target)
		}
		if err != nil {
			return err
		}
		if message.target != nil {
			if err := fill.Exec("the first attempt of message "+id, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1::uuid, 1, 'btw', $2, 'sent', $3::jsonb)`, id, strings.TrimPrefix(*message.target, "session:"), author); err != nil {
				return err
			}
		}
	}
	if err := fill.Exec("the drop of comments_one_owner_or_session", `alter table comments drop constraint if exists comments_one_owner_or_session`); err != nil {
		return err
	}
	if err := fill.Exec("a later build's post", `insert into comments (id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}', 'A post of a later build.')`,
		matrixMessageID(matrixLaterBuildsPost)); err != nil {
		return err
	}
	if err := fill.Exec("the stored answer", `update message_deliveries set reply_id = $2::uuid where message_id = $1::uuid`,
		matrixMessageID(matrixAnsweredWithdrawnMessage), matrixMessageID(matrixStoredAnswer)); err != nil {
		return err
	}
	for _, number := range []int{matrixWithdrawnMessage, matrixAnsweredWithdrawnMessage, matrixUnansweredWithdrawnMessage} {
		apitest.RequireTaken(t, "delete the person's message", fill.AsPerson(t, http.MethodDelete, "/api/v1/messages/"+matrixMessageID(number), nil), http.StatusOK)
	}
	withdrawn := httptest.NewRecorder()
	fill.handler.ServeHTTP(withdrawn, apitest.BrokerRequest(t, http.MethodDelete, "/api/v1/messages/"+matrixMessageID(matrixSessionWithdrawnMessage),
		map[string]any{"actor": session}, "Bearer agent-token", ""))
	apitest.RequireTaken(t, "delete the session's message", withdrawn, http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, apitest.BrokerTestPerson, person); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, model.ProjectPrivate, person); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

func writeStatedMessage(fill capabilityMatrixFill, id string, author model.Actor, parties []string, insert string, args ...any) error {
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	var at time.Time
	if err := tx.QueryRow(fill.ctx, `select now()`).Scan(&at); err != nil {
		return fmt.Errorf("read the time of message %s: %w", id, err)
	}
	node := graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(graphstore.MessageNode(id, "", parties, author, at))}, nil)
	if err := store.RunWrite(fill.ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("message "+id, insert, args...)
		graphstore.QueueCaused(b, node, graphstore.NoEvent)
		return nil
	}); err != nil {
		return fmt.Errorf("write message %s and its node: %w", id, err)
	}
	return tx.Commit(fill.ctx)
}

func matrixMessagesWant(gate map[string]apitest.MatrixWant, writer apitest.MatrixWant, byClass map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if want, gated := gate[class.Name]; gated {
			return want
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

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

var (
	matrixActingAuthor = map[string]apitest.MatrixWant{
		"writing-personal": apitest.WantAllowed(), "shared-agent": apitest.WantAllowed(), "service-token": apitest.WantAllowed(),
	}
	matrixPersonAuthor = map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}
)

func matrixSessionAuthorWant(want apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{
		"person-broker": want, "project-scoped": want, "box-sign-in": want,
	})
}

var matrixUnreadableTarget = map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")}

var matrixDirectCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetHidden(), map[string]apitest.MatrixWant{
	"project-scoped": apitest.WantDenied("PROJECT_SCOPE"),
})

var matrixStatedDirectCorrection = matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), map[string]apitest.MatrixWant{
	"person-broker": apitest.WantDenied("NOT_AN_ISSUE_MESSAGE"), "box-sign-in": apitest.WantDenied("NOT_AN_ISSUE_MESSAGE"),
	"project-scoped": apitest.WantDenied("PROJECT_SCOPE"),
})

var matrixPrivateMessageCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]apitest.MatrixWant{
	"browser": apitest.WantDenied("NOT_AUTHOR"), "project-scoped": apitest.WantDenied("PROJECT_SCOPE"),
})

var (
	matrixPostBody = map[string]any{"body": "A post the matrix makes."}
	matrixEditBody = map[string]any{"body": "An edit the matrix makes."}
)

var matrixLaterPostAtCall = apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "RECOVERY_UNREADABLE",
	Status: http.StatusServiceUnavailable, CallCode: "RECOVERY_UNREADABLE"}

var matrixLaterPostReply = capabilityMatrixCase{tool: "dispatch_message", state: "delivery-reply-to-a-later-builds-post",
	targets: map[string]string{"in_reply_to": matrixMessageID(matrixLaterBuildsPost)}, withheld: matrixPostBody,
	added: map[string]any{"attempt": 1},
	want: matrixMessagesWant(matrixIssuesGate, matrixLaterPostAtCall, map[string]apitest.MatrixWant{
		"browser": apitest.WantDenied("REPLY_FORBIDDEN"), "writing-personal": wantTargetHidden(),
		"shared-agent": wantTargetHidden(), "service-token": wantTargetHidden(),
	}),
	delegated:  &matrixLaterPostAtCall,
	restricted: &matrixLaterPostAtCall,
}

func TestAReplyToALaterBuildsPostIsDecidedAtTheCallWhileNoProjectIsPrivate(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["messages"], "browser")
	leaveNoPrivateProject(t, rig.CapabilityRig)
	reply := matrixLaterPostReply
	reply.want = matrixMessagesWant(matrixIssuesGate, matrixLaterPostAtCall, map[string]apitest.MatrixWant{"browser": apitest.WantDenied("REPLY_FORBIDDEN")})
	reply.delegated = new(apitest.WantDenied("DELEGATION_ONLY_TOKEN"))
	for _, class := range rig.Classes {
		capabilityMatrixRig{CapabilityRig: rig.CapabilityRig, class: class}.Run(t, reply)
	}
}

func TestACheckOfAnAnswerToADeletedMessageDecidesAsItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["messages"], "person-broker")
	const pattern = "/api/v2/messages/{id}/replies"
	route := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), http.MethodPost, pattern)
	body, err := json.Marshal(mergeMap(matrixPostBody, map[string]any{"attempt": 1, "actor": apitest.NamedSession(apitest.BrokerTestSession)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		message int
		want    apitest.MatrixWant
		status  int
	}{
		{"holding the answer", matrixAnsweredWithdrawnMessage, apitest.WantAllowed(), http.StatusOK},
		{"holding no answer", matrixUnansweredWithdrawnMessage, apitest.WantDenied("POST_DELETED"), http.StatusConflict},
	} {
		id := matrixMessageID(row.message)
		step := *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{
			Route: route, Path: strings.Replace(pattern, "{id}", id, 1), Values: core.StepPathForTest{"id": id}, Body: body,
		})
		advice := testserver.DirectStepAdvice(t, rig.Check, rig.class, step)
		if advice.Step.Verdict != row.want.Verdict || advice.Step.Code != row.want.Code {
			t.Errorf("a deleted message %s: the check answered %+v, want %s", row.name, *advice.Step, row.want)
		}
		call := testserver.ServeRawPairCall(t, rig.Call, rig.class, step)
		if call.Status != row.status || call.Code != row.want.Code {
			t.Errorf("a deleted message %s: the call answered %d %s, want %d %s", row.name, call.Status, call.Body, row.status, row.want.Code)
		}
	}
}

func TestACheckOfAnAnswerToADefinitionDecidesAsItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["messages"], "person-broker")
	const pattern = "/api/v2/messages/{id}/replies"
	route := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), http.MethodPost, pattern)
	const ended = 2 * core.SideQuestionWaitForTest
	for number, row := range []struct {
		name, writer, kept string
		age                time.Duration
		member             string
		want               apitest.MatrixWant
		status             int
		code               string
	}{
		{"an answer in time", apitest.BrokerTestSession, "", 0, "body", apitest.WantAllowed(), http.StatusAccepted, ""},
		{"an error report in time", apitest.BrokerTestSession, "", 0, "error", apitest.WantAllowed(), http.StatusAccepted, ""},
		{"an answer after the wait", apitest.BrokerTestSession, "", ended, "body", apitest.WantDenied("DEFINITION_ANSWER_LATE"), http.StatusConflict, "DEFINITION_ANSWER_LATE"},
		{"an answer after the kept one", apitest.BrokerTestSession, "The first machine.", ended, "body", apitest.WantAllowed(), http.StatusAccepted, ""},
		{"an answer to another session's question", "ses_another_writer", "", 0, "body", wantTargetNotReadable(), http.StatusNotFound, "MESSAGE_NOT_FOUND"},
	} {
		id := apitest.ChosenID("defd0000", number+1)
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			stored, err := twin.Database.Pool.Exec(t.Context(), `
				insert into definitions (id, person, artifact_id, project, words, writer, agent_question, agent_answer, created_at)
				select $1::uuid, $2, a.id, $3, '{node}', $4, 'What is a node?', nullif($5, ''), now() - $6::interval
				from artifacts a where a.issue_key = $7 limit 1
			`, id, apitest.BrokerTestPerson, matrixMessages, row.writer, row.kept, core.IntervalOfForTest(row.age), matrixMessagedKey(matrixMessagedIssue))
			if err != nil || stored.RowsAffected() != 1 {
				t.Fatalf("store the definition of %s: %v, %v", row.name, stored, err)
			}
		}
		body, err := json.Marshal(map[string]any{"attempt": 1, "actor": apitest.NamedSession(apitest.BrokerTestSession), row.member: "The machine it runs on."})
		if err != nil {
			t.Fatal(err)
		}
		step := *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{
			Route: route, Path: strings.Replace(pattern, "{id}", id, 1), Values: core.StepPathForTest{"id": id}, Body: body,
		})
		advice := testserver.DirectStepAdvice(t, rig.Check, rig.class, step).Step
		if advice.Verdict != row.want.Verdict || advice.Reason != row.want.Reason || advice.Code != row.want.Code {
			t.Errorf("%s: the check answered %+v, want %s", row.name, *advice, row.want)
		}
		without := apitest.WantRuleAtCall("REPLY_FORBIDDEN")
		if row.status == http.StatusNotFound {
			without = wantTargetNotReadable()
		}
		checked := rig.Ask(t, rig.class, "dispatch_message", map[string]string{"in_reply_to": id}, nil).Response
		asked := apitest.OneStep(t, row.name, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, checked))
		if asked.Verdict != without.Verdict || asked.Reason != without.Reason || asked.Code != without.Code {
			t.Errorf("%s: the check of a command, which leaves the attempt out, answered %+v, want %s", row.name, asked, without)
		}
		if call := testserver.ServeRawPairCall(t, rig.Call, rig.class, step); call.Status != row.status || call.Code != row.code {
			t.Errorf("%s: the call answered %d %s, want %d %s", row.name, call.Status, call.Body, row.status, row.code)
		}
	}
}

var capabilityMatrixMessagesCases = []capabilityMatrixCase{
	{tool: "dispatch_message", state: "post", traced: true,
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_message", state: "reply", traced: true,
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_message", state: "reply-to-another-issues-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixOtherIssueMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_message", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": `"` + matrixMessageID(matrixRootMessage) + `"`},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("MESSAGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("MESSAGE_INPUT")},
	{tool: "dispatch_message", state: "reply-to-a-deleted-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixWithdrawnMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("POST_DELETED"), nil)},
	{tool: "dispatch_message", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixMessagedKey(matrixClosedMessagedIssue)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_message", state: "on-a-private-issue",
		targets: map[string]string{"issue": matrixMessagesPrivate + "-1"}, withheld: matrixPostBody,
		want:   matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")}),
		unseen: &matrixUnseenTarget},
	{tool: "dispatch_message", state: "on-a-missing-issue",
		targets: map[string]string{"issue": matrixMessagedKey(999)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_message", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_message", state: "blank-body",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"body": "   "},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("INVALID_MESSAGE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_MESSAGE")},
	{tool: "dispatch_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"body": apitest.TheDecisionBlock},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil),
		restricted: matrixBodyBeforeTheTarget("DECISION_BLOCK_IN_BODY")},
	{tool: "dispatch_message", state: "delivery-reply",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)}, withheld: matrixPostBody,
		added: map[string]any{"attempt": 1},
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantRuleAtCall("REPLY_FORBIDDEN"), map[string]apitest.MatrixWant{
			"browser": apitest.WantDenied("REPLY_FORBIDDEN"),
		}),
		restricted: new(wantTargetNotReadable())},
	{tool: "dispatch_message", state: "delivery-reply-in-its-sessions-conversation",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixSessionConversationMessage)}, withheld: matrixPostBody,
		added: map[string]any{"attempt": 1},
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantRuleAtCall("REPLY_FORBIDDEN"), map[string]apitest.MatrixWant{
			"browser": apitest.WantDenied("REPLY_FORBIDDEN"),
		}),
		delegated:  new(apitest.WantRuleAtCall("DELEGATION_ONLY_TOKEN")),
		restricted: new(apitest.WantRuleAtCall("REPLY_FORBIDDEN"))},
	{tool: "dispatch_message", state: "delivery-reply-to-a-missing-message",
		targets: map[string]string{"in_reply_to": capabilityMissingID}, withheld: matrixPostBody,
		want:      matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]apitest.MatrixWant{"browser": apitest.WantDenied("REPLY_FORBIDDEN")}),
		delegated: new(wantTargetNotReadable())},
	matrixLaterPostReply,
	{tool: "dispatch_message", state: "persons-reply-in-a-targeted-thread",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_message", state: "in-the-delegated-project",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantAllowed(), nil), delegated: &matrixDelegatedAllowed,
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_message", state: "in-the-delegated-project-replying-to-another-projects-message",
		targets: map[string]string{"issue": apitest.CapabilityTitled}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("MESSAGE_INPUT"), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},

	{tool: "dispatch_send_to_agent", state: "send", traced: true,
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw"}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-its-conversation-beside-a-private-project",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-outside-its-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": "urn:uuid:" + matrixMessageID(matrixStatedDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixStatedDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantAllowed(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-a-missing-message",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": capabilityMissingID},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "body-holding-an-ask-block",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "body": apitest.TheDecisionBlock},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_edit_message", state: "own-session-message", traced: true,
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, withheld: matrixEditBody,
		want: matrixSessionAuthorWant(apitest.WantAllowed())},
	{tool: "dispatch_edit_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_edit_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_edit_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)}, withheld: matrixEditBody,
		want: matrixDirectCorrection},
	{tool: "dispatch_edit_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)}, withheld: matrixEditBody,
		want: matrixStatedDirectCorrection},
	{tool: "dispatch_edit_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)}, withheld: matrixEditBody,
		want: matrixSessionAuthorWant(apitest.WantDenied("POST_DELETED"))},
	{tool: "dispatch_edit_message", state: "missing-message",
		targets: map[string]string{"message": capabilityMissingID}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_edit_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)}, withheld: matrixEditBody,
		want: matrixPrivateMessageCorrection},
	{tool: "dispatch_edit_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_edit_message", state: "blank-body",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, policy: map[string]any{"body": "   "},
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("INVALID_MESSAGE"), nil)},
	{tool: "dispatch_edit_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, policy: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_delete_message", state: "own-session-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)},
		want:    matrixSessionAuthorWant(apitest.WantAllowed())},
	{tool: "dispatch_delete_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_delete_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_delete_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)},
		want:    matrixDirectCorrection},
	{tool: "dispatch_delete_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)},
		want:    matrixStatedDirectCorrection},
	{tool: "dispatch_delete_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)},
		want:    matrixSessionAuthorWant(apitest.WantDenied("POST_DELETED"))},
	{tool: "dispatch_delete_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixMessagesWant(matrixIssuesGate, apitest.WantDenied("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_delete_message", state: "missing-message",
		targets: map[string]string{"message": capabilityMissingID},
		want:    matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_delete_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)},
		want:    matrixPrivateMessageCorrection},
}
