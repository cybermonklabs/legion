//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	matrixPrivateAgentsMessage
	matrixLaterBuildsPost
)

func matrixMessageID(number int) string {
	return apitest.ChosenID("e55a6e00", number)
}

var _ = registerWriteMatrixFamily(writeMatrixFamily{
	name:    "messages",
	private: matrixMessagesPrivate,
	public:  matrixMessages,
	options: func(t *testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL}
	},
	fill:  fillWriteMatrixMessages,
	cases: writeMatrixMessagesCases,
	tests: []func(*testing.T){TestWriteMatrixMessages},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfMessages,
	},
})

func TestWriteMatrixMessages(t *testing.T) {
	fillWriteMatrixAlone(t, "messages")
	t.Parallel()
	runWriteMatrix(t, "messages")
}

func fillWriteMatrixMessages(t *testing.T, fill writeMatrixFill) error {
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
	acting := model.Actor{Kind: "session", ID: apitest.WriteActingSession}
	privateAgent := model.Actor{Kind: "session", ID: "ses_matrix_private"}
	if err := fill.Exec("the private project's agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, privateAgent.ID, matrixMessagesPrivate); err != nil {
		return err
	}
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
		matrixStatedDirectMessage:        {nil, &recipient, person, "A direct message whose conversation is the person's."},
		matrixTargetedIssueMessage:       {&posted, &recipient, person, "A message of the issue sent to a session."},
		matrixSessionConversationMessage: {nil, &ownSession, person, "A direct message to the broker's session."},
		matrixAnsweredWithdrawnMessage:   {&posted, &ownSession, person, "A message that its author deletes after its answer."},
		matrixUnansweredWithdrawnMessage: {&posted, &ownSession, person, "A message that its author deletes before its answer."},
		matrixStoredAnswer:               {&posted, nil, session, "The answer of the broker's session."},
		matrixPrivateAgentsMessage:       {nil, &recipient, privateAgent, "A message of the private project's agent in the person's conversation."},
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
		case matrixPrivateAgentsMessage:
			err = writeStatedMessage(fill, id, message.author, []string{"person:" + apitest.BrokerTestPerson},
				`insert into messages (id, author, body, target, in_reply_to) values ($1::uuid, $2::jsonb, $3, $4, $5::uuid)`,
				id, author, message.body, message.target, matrixMessageID(matrixStatedDirectMessage))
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
	apitest.AccessWrite(t, fill.database, "make "+matrixMessagesPrivate+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, apitest.BrokerTestPerson, person); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, model.ProjectPrivate, person); err != nil {
			return err
		}
		return nil
	})
	return nil
}

func writeStatedMessage(fill writeMatrixFill, id string, author model.Actor, parties []string, insert string, args ...any) error {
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

func matrixMessagesWant(gate map[string]apitest.CallWant, writer apitest.CallWant, byClass map[string]apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return func(class apitest.CredentialClass) apitest.CallWant {
		if want, gated := gate[class.Name]; gated {
			return want
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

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

var (
	matrixActingAuthor = map[string]apitest.CallWant{
		"writing-personal": apitest.CallTaken(), "shared-agent": apitest.CallTaken(), "service-token": apitest.CallTaken(),
	}
	matrixPersonAuthor = map[string]apitest.CallWant{"browser": apitest.CallTaken()}
)

func matrixSessionAuthorWant(want apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{
		"person-broker": want, "project-scoped": want, "box-sign-in": want,
	})
}

var matrixUnreadableTarget = map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")}

var matrixDirectCorrection = matrixMessagesWant(matrixIssuesGate, targetHidden, map[string]apitest.CallWant{
	"project-scoped": apitest.CallRefused("PROJECT_SCOPE"),
})

var matrixStatedDirectCorrection = matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), map[string]apitest.CallWant{
	"browser": apitest.CallRefused("NOT_AN_ISSUE_MESSAGE"), "project-scoped": apitest.CallRefused("PROJECT_SCOPE"),
})

var matrixPrivateMessageCorrection = matrixMessagesWant(matrixIssuesGate, targetHidden, map[string]apitest.CallWant{
	"browser": apitest.CallRefused("NOT_AUTHOR"), "project-scoped": apitest.CallRefused("PROJECT_SCOPE"),
})

var (
	matrixPostedBody = "A post the matrix makes."
	matrixEditedBody = "An edit the matrix makes."
)

var matrixLaterPost = apitest.CallAnswers(http.StatusServiceUnavailable, "RECOVERY_UNREADABLE")

var matrixLaterPostReply = writeMatrixCase{tool: "dispatch_message", state: "delivery-reply-to-a-later-builds-post",
	targets: map[string]string{"in_reply_to": matrixMessageID(matrixLaterBuildsPost)}, arguments: map[string]any{"body": matrixPostedBody},
	added: map[string]any{"attempt": 1},
	want: matrixMessagesWant(matrixIssuesGate, matrixLaterPost, map[string]apitest.CallWant{
		"browser": apitest.CallRefused("REPLY_FORBIDDEN"), "writing-personal": targetHidden,
		"shared-agent": targetHidden, "service-token": targetHidden,
	}),
	delegated:  &matrixLaterPost,
	restricted: &matrixLaterPost,
}

func TestAReplyToALaterBuildsPostWhileNoProjectIsPrivate(t *testing.T) {
	fillWriteMatrixAlone(t, "messages")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["messages"], "browser")
	leaveNoPrivateProject(t, rig.WriteRig)
	reply := matrixLaterPostReply
	reply.want = matrixMessagesWant(matrixIssuesGate, matrixLaterPost, map[string]apitest.CallWant{"browser": apitest.CallRefused("REPLY_FORBIDDEN")})
	reply.delegated = new(apitest.CallRefused("DELEGATION_ONLY_TOKEN"))
	for _, class := range rig.Classes {
		writeMatrixRig{WriteRig: rig.WriteRig, class: class}.Run(t, reply)
	}
}

func TestAnAnswerToADeletedMessage(t *testing.T) {
	fillWriteMatrixAlone(t, "messages")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["messages"], "person-broker")
	for _, row := range []struct {
		name    string
		message int
		reached string
		want    apitest.CallWant
	}{
		{"holding the answer", matrixAnsweredWithdrawnMessage, apitest.BrokerTestSession, apitest.CallAnswers(http.StatusOK, "")},
		{"holding no answer", matrixUnansweredWithdrawnMessage, apitest.BrokerTestSession, apitest.CallAnswers(http.StatusConflict, "POST_DELETED")},
		{"holding another session's answer", matrixAnsweredWithdrawnMessage, "session-another", apitest.CallAnswers(http.StatusConflict, "POST_DELETED")},
		{"holding no answer of another session", matrixUnansweredWithdrawnMessage, "session-another", apitest.CallAnswers(http.StatusConflict, "POST_DELETED")},
	} {
		id := matrixMessageID(row.message)
		apitest.SeedExec(t, rig.Database, "the session of the attempt", `update message_deliveries set session_id = $2 where message_id = $1::uuid`, id, row.reached)
		call := rig.SendCall(t, rig.class, http.MethodPost, "/api/v2/messages/{id}/replies", "/api/v2/messages/"+id+"/replies",
			map[string]any{"body": matrixPostedBody, "attempt": 1, "actor": apitest.NamedSession(apitest.BrokerTestSession)})
		apitest.RequireCall(t, "a deleted message "+row.name, call, row.want)
	}
}

var writeMatrixMessagesCases = []writeMatrixCase{
	{tool: "dispatch_message", state: "post",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_message", state: "reply",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_message", state: "reply-to-another-issues-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"in_reply_to": matrixMessageID(matrixOtherIssueMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_message", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"in_reply_to": `"` + matrixMessageID(matrixRootMessage) + `"`, "body": matrixPostedBody},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("MESSAGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("MESSAGE_INPUT")},
	{tool: "dispatch_message", state: "reply-to-a-deleted-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"in_reply_to": matrixMessageID(matrixWithdrawnMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("POST_DELETED"), nil)},
	{tool: "dispatch_message", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixMessagedKey(matrixClosedMessagedIssue)}, arguments: map[string]any{"body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_message", state: "on-a-private-issue",
		targets: map[string]string{"issue": matrixMessagesPrivate + "-1"}, arguments: map[string]any{"body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_message", state: "on-a-missing-issue",
		targets: map[string]string{"issue": matrixMessagedKey(999)}, arguments: map[string]any{"body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_message", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"body": matrixPostedBody},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), matrixProvingSession)},
	{tool: "dispatch_message", state: "blank-body",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"body": "   "},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("INVALID_MESSAGE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_MESSAGE")},
	{tool: "dispatch_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"body": apitest.TheDecisionBlock},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil),
		restricted: matrixBodyBeforeTheTarget("DECISION_BLOCK_IN_BODY")},
	{tool: "dispatch_message", state: "delivery-reply",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)}, arguments: map[string]any{"body": matrixPostedBody},
		added:      map[string]any{"attempt": 1},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("REPLY_FORBIDDEN"), nil),
		restricted: &targetHidden},
	{tool: "dispatch_message", state: "delivery-reply-in-its-sessions-conversation",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixSessionConversationMessage)}, arguments: map[string]any{"body": matrixPostedBody},
		added: map[string]any{"attempt": 1},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), map[string]apitest.CallWant{
			"browser": apitest.CallRefused("REPLY_FORBIDDEN"), "writing-personal": apitest.CallRefused("REPLY_FORBIDDEN"),
			"shared-agent": apitest.CallRefused("REPLY_FORBIDDEN"), "service-token": apitest.CallRefused("REPLY_FORBIDDEN"),
		}),
		delegated: &matrixDelegatedTaken},
	{tool: "dispatch_message", state: "delivery-reply-to-a-missing-message",
		targets: map[string]string{"in_reply_to": writeMissingID}, arguments: map[string]any{"body": matrixPostedBody},
		want:      matrixMessagesWant(matrixIssuesGate, targetHidden, map[string]apitest.CallWant{"browser": apitest.CallRefused("REPLY_FORBIDDEN")}),
		delegated: &targetHidden},
	matrixLaterPostReply,
	{tool: "dispatch_message", state: "persons-reply-in-a-targeted-thread",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, arguments: map[string]any{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_message", state: "in-the-delegated-project",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"body": matrixPostedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallTaken(), nil), delegated: &matrixDelegatedTaken,
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_message", state: "in-the-delegated-project-replying-to-another-projects-message",
		targets: map[string]string{"issue": apitest.WriteIssueTitled}, arguments: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage), "body": matrixPostedBody},
		want:       matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("MESSAGE_INPUT"), nil),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},

	{tool: "dispatch_send_to_agent", state: "send",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-beside-a-private-project-in-a-conversation-that-names-nobody",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixDirectMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-outside-its-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixRootMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-a-private-projects-agent-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixPrivateAgentsMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("MESSAGE_INPUT"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_send_to_agent", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": "urn:uuid:" + matrixMessageID(matrixStatedDirectMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-a-readable-conversation",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixStatedDirectMessage), "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallTaken(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-a-missing-message",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "in_reply_to": writeMissingID, "body": matrixPostedBody},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "body-holding-an-ask-block",
		targets: map[string]string{"session": apitest.UnreadableRowRecipient}, arguments: map[string]any{"delivery": "btw", "body": apitest.TheDecisionBlock},
		want: matrixMessagesWant(matrixPersonRouteGate, apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_edit_message", state: "own-session-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixSessionAuthorWant(apitest.CallTaken())},
	{tool: "dispatch_edit_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_edit_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_edit_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixDirectCorrection},
	{tool: "dispatch_edit_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixStatedDirectCorrection},
	{tool: "dispatch_edit_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixSessionAuthorWant(apitest.CallRefused("POST_DELETED"))},
	{tool: "dispatch_edit_message", state: "missing-message",
		targets: map[string]string{"message": writeMissingID}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixMessagesWant(matrixIssuesGate, targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_edit_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		want: matrixPrivateMessageCorrection},
	{tool: "dispatch_edit_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)}, arguments: map[string]any{"body": matrixEditedBody},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_edit_message", state: "blank-body",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, arguments: map[string]any{"body": "   "},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("INVALID_MESSAGE"), nil)},
	{tool: "dispatch_edit_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, arguments: map[string]any{"body": apitest.TheDecisionBlock},
		want: matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_delete_message", state: "own-session-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)},
		want:    matrixSessionAuthorWant(apitest.CallTaken())},
	{tool: "dispatch_delete_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_delete_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_delete_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)},
		want:    matrixDirectCorrection},
	{tool: "dispatch_delete_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)},
		want:    matrixStatedDirectCorrection},
	{tool: "dispatch_delete_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)},
		want:    matrixSessionAuthorWant(apitest.CallRefused("POST_DELETED"))},
	{tool: "dispatch_delete_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixMessagesWant(matrixIssuesGate, apitest.CallRefused("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_delete_message", state: "missing-message",
		targets: map[string]string{"message": writeMissingID},
		want:    matrixMessagesWant(matrixIssuesGate, targetHidden, matrixUnreadableTarget)},
	{tool: "dispatch_delete_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)},
		want:    matrixPrivateMessageCorrection},
}
