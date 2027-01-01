//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func newAnswersFixtureOn(t *testing.T, c clock.Clock, intercepts ...func(http.ResponseWriter, *http.Request) bool) *testserver.AnswersFixture {
	t.Helper()
	return testserver.NewAnswersFixtureWith(t, c, nil, intercepts...)
}

// inBothRecordings runs test on a server whose writes record their recipients at the commit, and on
// one whose outbox records them once it sent, as the server's default has it.
func inBothRecordings(t *testing.T, test func(t *testing.T, f *testserver.AnswersFixture)) {
	t.Helper()
	for name, atCommit := range map[string]bool{"recorded at the commit": true, "recorded at the send": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixtureServing(t, testserver.TestServerOptions{RecipientsAtCommit: atCommit})
			test(t, f)
			var marked bool
			if err := f.Database.Pool.QueryRow(context.Background(), `select exists (select from event_recipients_written)`).Scan(&marked); err != nil {
				t.Fatalf("read whether a write left a mark: %v", err)
			}
			if marked != atCommit {
				t.Fatalf("the writes left a mark=%t, want %t", marked, atCommit)
			}
		})
	}
}

var answersAlice = model.Actor{Kind: "user", ID: "alice"}

var answersAliceProven = model.Actor{Kind: "user", ID: "alice", Proven: true}

func TestSessionAnswersListsAPersonsAnswerToTheSessionsAsk(t *testing.T) {
	t.Parallel()
	start := time.Now().UTC().Truncate(time.Microsecond)
	fake := clocktest.New(start)
	f := newAnswersFixtureOn(t, fake)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answered := f.Answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	f.PublishOutbox(t)

	now := start.Add(time.Minute)
	fake.Set(now)
	listed := f.List(t, apitest.AnswersSession, "")
	if listed.SessionID != apitest.AnswersSession || listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("answers = %+v, want one item for %s", listed, apitest.AnswersSession)
	}
	if want := now.Add(-72 * time.Hour); !listed.Since.Equal(want) {
		t.Fatalf("since = %s, want %s: 72 hours before the server's now at the read, %s", listed.Since, want, now)
	}
	item := listed.Items[0]
	if item.Kind != model.SessionAnswerKindAnswer || item.Relation != model.SessionAnswerRelationAnsweredYourAsk || item.ID != askID {
		t.Fatalf("item = %+v, want the answer to ask %s", item, askID)
	}
	if item.Author != answersAlice || item.Text != "Postgres, for the pool." || !slices.Equal(item.Selected, []string{"Postgres"}) || item.Replaced {
		t.Fatalf("item words = %+v, want alice's answer word for word", item)
	}
	if !item.At.Equal(answered.Answer.At) || item.EditedAt != nil {
		t.Fatalf("item at = %s edited %v, want the answer's time %s", item.At, item.EditedAt, answered.Answer.At)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != "Which database backs the queue?" {
		t.Fatalf("item ask = %+v, want the session's whole question", item.Ask)
	}
	f.IssuePlace(t, item, "ask")

	if bearer := apitest.SessionRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+apitest.AnswersSession+"/answers", nil); bearer.Code != http.StatusOK {
		t.Fatalf("bearer read: status=%d body=%s", bearer.Code, bearer.Body.String())
	}
}

func TestSessionAnswersListsAReplacedAnswerOnceAtItsLatestWords(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	first := f.Answer(t, askID, []string{"SQLite"}, "SQLite for now.", nil)
	second := f.Answer(t, askID, []string{"Postgres"}, "Postgres after all.", &first.Answer.At)
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != askID || item.Text != "Postgres after all." || !slices.Equal(item.Selected, []string{"Postgres"}) || !item.Replaced {
		t.Fatalf("item = %+v, want the latest answer marked replaced", item)
	}
	if !item.At.Equal(second.Answer.At) {
		t.Fatalf("item at = %s, want the latest answer's time %s", item.At, second.Answer.At)
	}
}

func TestSessionAnswersTreatsAnAnswerAfterWithdrawalAsNew(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	first := f.Answer(t, askID, []string{"SQLite"}, "SQLite for now.", nil)
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "open", "expected_answer_at": first.Answer.At,
	}, "alice")
	apitest.RequireTaken(t, "withdraw the first answer", response, http.StatusOK)
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	full := f.List(t, apitest.AnswersSession, "")
	if len(full.Items) != 1 || full.Items[0].WithdrawnAt == nil {
		t.Fatalf("before the next answer, the ledger returned %+v, want the withdrawn answer", full.Items)
	}
	second := f.Answer(t, askID, []string{"Postgres"}, "Postgres after all.", nil)
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)

	item := f.Only(t, apitest.AnswersSession)
	changes := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	if len(changes.Changed) != 1 || len(changes.Removed) != 0 {
		t.Fatalf("the new answer's delta is %+v, want the changed answer", changes)
	}
	for _, got := range []displaymodel.SessionAnswerWithTrees{item, changes.Changed[0]} {
		if got.ID != askID || !got.At.Equal(second.Answer.At) || got.WithdrawnAt != nil || got.Replaced {
			t.Errorf("the new answer is %+v, want the answer at %s without a replacement mark", got, second.Answer.At)
		}
	}
}

// The answer listed is the one the ask's node holds, as every read of an answer reads it (R3). The
// row and the node differ only where a process of the release before wrote the row alone; here
// the row alone is rewritten with other words and another selection, and the list reads alice's
// answer as the node holds it.
func TestSessionAnswersListsTheAnswerTheAsksNodeHolds(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answered := f.Answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	f.PublishOutbox(t)
	if tag, err := f.Database.Pool.Exec(context.Background(), `
		update asks set answer = jsonb_set(jsonb_set(answer, '{text}', to_jsonb('SQLite, as the row alone says.'::text)), '{selected}', '["SQLite"]')
		where id = $1
	`, askID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite the row's answer of ask %s alone, as the release before writes it: %v", askID, err)
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != askID || item.Author != answersAlice || item.Text != "Postgres, for the pool." || !slices.Equal(item.Selected, []string{"Postgres"}) {
		t.Fatalf("item = %+v, want alice's answer as the ask's node holds it, not the row's words", item)
	}
	if !item.At.Equal(answered.Answer.At) {
		t.Fatalf("item at = %s, want the answer's time %s", item.At, answered.Answer.At)
	}
}

func TestSessionAnswersListsAPersonsReplyOnTheSessionsAsk(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	reply := f.Comment(t, map[string]any{"body": "Which pool size do you need?", "ask_id": askID}, "alice")
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	if item.Kind != model.SessionAnswerKindComment || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk || item.ID != reply {
		t.Fatalf("item = %+v, want the reply %s on the session's ask", item, reply)
	}
	if item.Author != answersAliceProven || item.Text != "Which pool size do you need?" {
		t.Fatalf("item words = %+v", item)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != "Which database backs the queue?" {
		t.Fatalf("item ask = %+v, want the ask the reply is in", item.Ask)
	}
	f.IssuePlace(t, item, "comment")
}

func TestSessionAnswersListsAReplyInTheSessionsCommentThread(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Comment(t, map[string]any{"body": "I will cut the release on Friday."}, apitest.AnswersSession)
	reply := f.Comment(t, map[string]any{"body": "Friday works.", "reply_to": root}, "alice")
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedInCommentThread || item.Text != "Friday works." || item.Ask != nil {
		t.Fatalf("item = %+v, want alice's reply %s in the thread", item, reply)
	}
	f.IssuePlace(t, item, "comment")
}

func TestSessionAnswersListsACommentOnADocumentTheSessionWrote(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/projects/ANS/artifacts", map[string]any{
		"name": "Rollout plan", "content": "# Rollout plan\n\nShip on Friday.\n", "actor": apitest.AnswersActor(apitest.AnswersSession),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	comment := f.Write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Friday is a freeze day."}, "alice")
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationCommentedOnDocument || item.Text != "Friday is a freeze day." {
		t.Fatalf("item = %+v, want alice's comment %s on the document", item, comment)
	}
	if item.Owner == nil || item.Owner.Document == nil || item.Owner.Issue != nil ||
		*item.Owner.Document != (model.OpenAskDocument{Project: "ANS", Slug: document.Slug, Name: document.Name}) {
		t.Fatalf("item owner = %+v, want the project document %s", item.Owner, document.Slug)
	}
	if want := "dispatch://ANS/artifact/" + document.Slug + "/comment/" + comment; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if want := "/projects/ANS/documents/" + document.Slug + "?comment=" + comment; item.Href != want {
		t.Fatalf("item href = %q, want %s", item.Href, want)
	}
}

// A person's reply under another person's comment on a document the session wrote reaches the
// session through the document's author route, so its list carries the reply. A reply carries
// replied_in_a_comment_thread, which sessionanswers.List ranks above commented_on_a_document.
func TestSessionAnswersListsAPersonsReplyInAThreadOnADocumentTheSessionWrote(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/projects/ANS/artifacts", map[string]any{
		"name": "Rollout plan", "content": "# Rollout plan\n\nShip on Friday.\n", "actor": apitest.AnswersActor(apitest.AnswersSession),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	root := f.Write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Friday is a freeze day."}, "bob")
	reply := f.Write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Then Monday.", "reply_to": root}, "alice")
	f.PublishOutbox(t)

	if topics := f.Destinations(t, "comment.created", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(apitest.AnswersSession)) {
		t.Fatalf("reply destinations = %v, want the session that wrote the document", topics)
	}
	listed := f.List(t, apitest.AnswersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 {
		t.Fatalf("answers = %+v, want bob's comment and alice's reply", listed)
	}
	item := listed.Items[0]
	if item.ID != reply || item.Kind != model.SessionAnswerKindComment || item.Relation != model.SessionAnswerRelationRepliedInCommentThread ||
		item.Author != answersAliceProven || item.Text != "Then Monday." || item.Ask != nil {
		t.Fatalf("newest item = %+v, want alice's reply %s in the thread", item, reply)
	}
	if item.Owner == nil || item.Owner.Document == nil || item.Owner.Issue != nil ||
		*item.Owner.Document != (model.OpenAskDocument{Project: "ANS", Slug: document.Slug, Name: document.Name}) {
		t.Fatalf("item owner = %+v, want the project document %s", item.Owner, document.Slug)
	}
	if want := "dispatch://ANS/artifact/" + document.Slug + "/comment/" + reply; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if rootItem := listed.Items[1]; rootItem.ID != root || rootItem.Relation != model.SessionAnswerRelationCommentedOnDocument {
		t.Fatalf("older item = %+v, want bob's comment %s on the document", rootItem, root)
	}
	f.Empty(t, apitest.AnswersOther)
}

func TestSessionAnswersListsACommentOnAnIssueRoutedToTheSession(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	comment := f.Comment(t, map[string]any{"body": "Please take the flaky test next."}, "alice")
	f.PublishOutbox(t)

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationCommentedOnIssue || item.Text != "Please take the flaky test next." {
		t.Fatalf("item = %+v, want alice's comment %s on the routed issue", item, comment)
	}
	f.IssuePlace(t, item, "comment")
}

func TestSessionAnswersListsAMention(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	comment := f.Comment(t, map[string]any{
		"body": "@answers, can you look at the queue?", "mentions": []map[string]any{{"target": "session:" + apitest.AnswersSession}},
	}, "alice")
	f.PublishOutbox(t)
	if !f.SentCommentDelivery(t, comment, apitest.AnswersSession) {
		t.Fatal("the mention was not delivered to the session")
	}
	if slices.Contains(f.Destinations(t, "comment.created", comment), contracts.LegacyAgentSubject(apitest.AnswersSession)) {
		t.Fatal("the comment also reached the session's own topic; this case is the mention alone (S3)")
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationMentionedYou || item.Text != "@answers, can you look at the queue?" {
		t.Fatalf("item = %+v, want the mention %s", item, comment)
	}
	f.IssuePlace(t, item, "comment")
	f.Empty(t, apitest.AnswersOther)
}

func TestSessionAnswersListsATargetedMessage(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	direct := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Status, please.", "delivery": "btw"}, "alice")
	onIssue := f.Message(t, map[string]any{"body": "Pick this up.", "target": "session:" + apitest.AnswersSession, "delivery": "btw"}, "alice")

	listed := f.List(t, apitest.AnswersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != onIssue || listed.Items[1].ID != direct {
		t.Fatalf("answers = %+v, want the issue message then the direct one", listed)
	}
	for _, item := range listed.Items {
		if item.Kind != model.SessionAnswerKindMessage || item.Relation != model.SessionAnswerRelationSentYouMessage || item.Author != answersAliceProven {
			t.Fatalf("item = %+v, want a message alice sent the session", item)
		}
	}
	f.IssuePlace(t, listed.Items[0], "message")
	if item := listed.Items[1]; item.Text != "Status, please." || item.Owner != nil || item.Ref != nil || item.Href != "/agents/"+apitest.AnswersSession+"/live" {
		t.Fatalf("direct message item = %+v, want no owner, no ref and the session's conversation link", item)
	}
	f.Empty(t, apitest.AnswersOther)
}

func TestAFailureReportedInTheWordsOfAReplacedAttemptIsRefused(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	message := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Status, please.", "delivery": "btw"}, "alice")
	fail := func(text string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/messages/"+message+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": apitest.AnswersSession}, "attempt": 1, "error": text,
		})
	}

	for _, words := range []string{
		"superseded by a retry in another mode; it may already have been delivered",
		"not sent: replaced by a retry in another mode",
	} {
		refused := fail(words)
		if code := apitest.DecodeBody[struct{ Code string }](t, refused).Code; refused.Code != http.StatusBadRequest || code != "INVALID_MESSAGE" {
			t.Fatalf("a failure in the server's own words %q: status=%d body=%s, want 400 INVALID_MESSAGE", words, refused.Code, refused.Body.String())
		}
	}
	if item := f.Only(t, apitest.AnswersSession); item.ID != message {
		t.Fatalf("item = %+v, want the message %s, whose attempt has not failed", item, message)
	}

	if failed := fail("No active model on session"); failed.Code != http.StatusOK {
		t.Fatalf("a failure in the session's own words: status=%d body=%s", failed.Code, failed.Body.String())
	}
	f.Empty(t, apitest.AnswersSession)
}

func TestSessionAnswersListsABroadcastCopy(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	response := apitest.PostBroadcast(t, f.Handler, map[string]any{
		"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{apitest.AnswersSession, apitest.AnswersOther},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	copies := map[string]string{}
	for _, recipient := range testserver.AwaitBroadcastDeliveries(t, f.Handler, apitest.DecodeBody[apitest.BroadcastResponse](t, response).ID).Recipients {
		if len(recipient.Message.Deliveries) != 1 || recipient.Message.Deliveries[0].State != "sent" {
			t.Fatalf("recipient %s deliveries = %+v, want one sent attempt", recipient.SessionID, recipient.Message.Deliveries)
		}
		copies[recipient.SessionID] = recipient.Message.ID
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != copies[apitest.AnswersSession] || item.Relation != model.SessionAnswerRelationSentYouMessage || item.Text != "Stand down and report status." {
		t.Fatalf("item = %+v, want the session's own copy %s", item, copies[apitest.AnswersSession])
	}
	if item.Owner != nil || item.Ref != nil || item.Href != "/agents/"+apitest.AnswersSession+"/live" {
		t.Fatalf("broadcast copy place = %+v", item)
	}
	if other := f.Only(t, apitest.AnswersOther); other.ID != copies[apitest.AnswersOther] {
		t.Fatalf("the other session's item = %+v, want its own copy %s", other, copies[apitest.AnswersOther])
	}
}

// The list marks a message targeted (model.SessionAnswer.Targeted) where the session's own
// delivery reached it, whatever its target names, read as a host reads it, through both answers
// routes with command_outcomes=true, over what the API and the real outbox recorded: a person's
// direct Send, a message on the issue routed to the session that names the session as its target,
// the session's broadcast copy, a targeted message both sources hold, a Send to a role the session
// holds on the issue and a person's reply in its thread, which takes its root's target, the same
// two on no issue, and the session's commands. The stand-in listener's role lookup names the
// session as the role's live holder, so each send to the role resolves to it. No route stores a
// message on no issue for a role, and the event log takes no event of one, so those two messages
// and their attempts are written in SQL. Each command keeps the outcome main lists: the one the
// session posted where it posted a final one (ran and refused by a reply, not_sent by a failed
// receipt alone), and not_known for one still running whose only reply is the notice that it runs,
// one accepted with no reply, and one the listener only stored (queued) and the session never
// accepted. A direct Send that the unavailable listener has not taken is marked while its delivery is
// still pending; it is sent as the web app sends it, which waits for no delivery, since the
// server's wait ends on its clock and the clock stands still here. A message on the routed issue
// that names no target, one on an issue the session claims, a person's reply to a message the
// session wrote on an issue with neither, and a person's reply on an ask the session follows each
// reach the session through that route alone, and none is marked. A message has no follow route (a
// follow routes ask and comment events alone), so the follow is a comment's. Each list lists every
// item once.
func TestSessionAnswersMarksTheMessagesTargetedAtTheSession(t *testing.T) {
	t.Parallel()
	var storeOnly, unavailable atomic.Bool
	const role = "reviewer"
	f := newAnswersFixtureOn(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		switch {
		case unavailable.Load():
			http.Error(w, `{"error":"the listener is restarting"}`, http.StatusServiceUnavailable)
		case storeOnly.Load():
			_, _ = w.Write([]byte(`{"event_id":"envelope-stored","recipient":"` + apitest.AnswersSession + `","state":"stopped","last_seen":1700000000000}`))
		default:
			return false
		}
		return true
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/roles/"+role {
			return false
		}
		_, _ = w.Write([]byte(`{"role":"` + role + `","holder":"` + apitest.AnswersSession + `","title":"Answers","capabilities":["aside","btw","steer"]}`))
		return true
	})
	f.Route(t, "session:"+apitest.AnswersSession)
	type targetedCase struct {
		ID       string                            `json:"id"`
		Targeted bool                              `json:"targeted"`
		Outcome  model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty"`
	}
	cases := map[string]targetedCase{}
	newIssue := func(title string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "ANS", "title": title, "spec": "The issue's spec.",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	direct := func(body, delivery string) string {
		t.Helper()
		return f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
			map[string]any{"body": body, "delivery": delivery}, "alice")
	}
	command := func(line string, reply map[string]any, status int) string {
		t.Helper()
		id := direct(line, "steer")
		if response := apitest.AcceptDelivery(t, f.Handler, id, 1, apitest.AnswersSession); response.Code != http.StatusOK {
			t.Fatalf("accept %q: status=%d body=%s", line, response.Code, response.Body.String())
		}
		if reply != nil {
			reply["attempt"] = 1
			reply["actor"] = apitest.AnswersActor(apitest.AnswersSession)
			if response := apitest.BearerRequest(t, f.Handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", reply); response.Code != status {
				t.Fatalf("reply to %q: status=%d body=%s, want %d", line, response.Code, response.Body.String(), status)
			}
		}
		return id
	}

	cases["a direct Send"] = targetedCase{ID: direct("Status, please.", "steer"), Targeted: true}
	cases["a message on the routed issue sent to the session"] = targetedCase{ID: f.Message(t, map[string]any{
		"body": "Pick this up.", "target": "session:" + apitest.AnswersSession, "delivery": "btw",
	}, "alice"), Targeted: true}
	bothSources := f.Message(t, map[string]any{
		"body": "Read the queue's notes.", "target": "session:" + apitest.AnswersSession, "delivery": "btw",
	}, "alice")
	cases["a message sent to the session that both sources hold"] = targetedCase{ID: bothSources, Targeted: true}
	broadcast := apitest.PostBroadcast(t, f.Handler, map[string]any{
		"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{apitest.AnswersSession, apitest.AnswersOther},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	copies := map[string]string{}
	for _, recipient := range testserver.AwaitBroadcastDeliveries(t, f.Handler, apitest.DecodeBody[apitest.BroadcastResponse](t, broadcast).ID).Recipients {
		copies[recipient.SessionID] = recipient.Message.ID
	}
	cases["the session's broadcast copy"] = targetedCase{ID: copies[apitest.AnswersSession], Targeted: true}
	sentToSession := func(id string) {
		t.Helper()
		var session, state string
		if err := f.Database.Pool.QueryRow(context.Background(), `
			select session_id, state from message_deliveries where message_id = $1 order by attempt desc limit 1
		`, id).Scan(&session, &state); err != nil || session != apitest.AnswersSession || state != model.DeliveryStateSent {
			t.Fatalf("message %s's newest attempt went to %q in state %q (%v), want sent to %s", id, session, state, err, apitest.AnswersSession)
		}
	}
	toRole := "role:" + role
	roleRoot := f.Message(t, map[string]any{"body": "Review the pool change.", "target": toRole, "delivery": "btw"}, "alice")
	sentToSession(roleRoot)
	cases["a Send to the session's role on the issue"] = targetedCase{ID: roleRoot, Targeted: true}
	roleReply := f.Message(t, map[string]any{"body": "The diff is up.", "in_reply_to": roleRoot}, "alice")
	testserver.AwaitIntentsSettled(t, f.Database, roleReply)
	sentToSession(roleReply)
	cases["a person's reply in the role's thread on the issue"] = targetedCase{ID: roleReply, Targeted: true}
	issueless := func(statement, from string) string {
		t.Helper()
		var id string
		if err := f.Database.Pool.QueryRow(context.Background(), statement, from).Scan(&id); err != nil {
			t.Fatalf("write a message on no issue to %s: %v", toRole, err)
		}
		if _, err := f.Database.Pool.Exec(context.Background(), `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, 'btw', $2, 'sent', author from messages where id = $1
		`, id, apitest.AnswersSession); err != nil {
			t.Fatalf("write message %s's attempt sent to %s: %v", id, apitest.AnswersSession, err)
		}
		return id
	}
	issuelessRoot := issueless(`
		insert into messages (author, body, target)
		select author, 'Review the queue.', target from messages where id = $1
		returning id::text
	`, roleRoot)
	cases["an issue-less Send to the session's role"] = targetedCase{ID: issuelessRoot, Targeted: true}
	cases["a person's reply in the issue-less role thread"] = targetedCase{ID: issueless(`
		insert into messages (author, body, target, in_reply_to)
		select author, 'Any news on the queue?', target, id from messages where id = $1
		returning id::text
	`, issuelessRoot), Targeted: true}
	cases["a command that ran"] = targetedCase{ID: command("/effort high", map[string]any{
		"body": "Thinking set to high.", "command_outcome": "ran",
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandRan}
	cases["a command the session refused"] = targetedCase{ID: command("/new", map[string]any{
		"body": "/new runs only in the session's own terminal; nothing was sent.", "command_outcome": "refused",
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandRefused}
	cases["a command the session did not send"] = targetedCase{ID: command("!echo hello", map[string]any{
		"error": "Canceled before handoff.", "command_outcome": "not_sent",
	}, http.StatusOK), Targeted: true, Outcome: model.SessionAnswerCommandNotSent}
	cases["a command still running, its notice posted"] = targetedCase{ID: command("/cost", map[string]any{
		"body": apitest.WaitingForCost,
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}
	cases["a command accepted with no reply"] = targetedCase{ID: command("/silent", nil, 0), Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}
	storeOnly.Store(true)
	stored := direct("/usage", "steer")
	storeOnly.Store(false)
	var storedState string
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select state from message_deliveries where message_id = $1 and attempt = 1
	`, stored).Scan(&storedState); err != nil || storedState != model.DeliveryStateQueued {
		t.Fatalf("the command the listener only stored has attempt 1 in state %q (%v), want %s", storedState, err, model.DeliveryStateQueued)
	}
	cases["a command the listener only stored"] = targetedCase{ID: stored, Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}

	routed := f.Message(t, map[string]any{"body": "Ship it today."}, "alice")
	cases["a message on the routed issue with no target"] = targetedCase{ID: routed}
	claimed := newIssue("Claimed by the session")
	if response := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+claimed+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody(apitest.AnswersSession, "Answers"),
	}); response.Code != http.StatusOK {
		t.Fatalf("claim %s as %s: status=%d body=%s", claimed, apitest.AnswersSession, response.Code, response.Body.String())
	}
	onClaimed := f.Write(t, http.MethodPost, "/api/v1/issues/"+claimed+"/messages", map[string]any{"body": "The claim is yours."}, "alice")
	cases["a message on the issue the session claims"] = targetedCase{ID: onClaimed}
	followed := newIssue("An ask the session follows")
	askID := f.Write(t, http.MethodPost, "/api/v1/issues/"+followed+"/asks", map[string]any{
		"question": "Which queue drains first?", "options": []map[string]string{{"label": "Retry"}, {"label": "Dead letter"}},
	}, apitest.AnswersOther)
	f.Follow(t, http.MethodPut, askID, apitest.AnswersSession)
	onFollowed := f.Write(t, http.MethodPost, "/api/v1/issues/"+followed+"/comments", map[string]any{
		"body": "The retry queue drains first.", "ask_id": askID,
	}, "alice")
	cases["a reply on an ask the session follows"] = targetedCase{ID: onFollowed}
	authored := newIssue("Where the session wrote")
	root := f.Write(t, http.MethodPost, "/api/v1/issues/"+authored+"/messages", map[string]any{"body": "The deploy is blocked on review."}, apitest.AnswersSession)
	authorReply := f.Write(t, http.MethodPost, "/api/v1/issues/"+authored+"/messages", map[string]any{
		"body": "I will review it now.", "in_reply_to": root,
	}, "alice")
	cases["a reply to a message the session wrote"] = targetedCase{ID: authorReply}
	f.PublishOutbox(t)

	topic := contracts.LegacyAgentSubject(apitest.AnswersSession)
	for _, reached := range []struct{ eventType, id string }{
		{"message.created", routed}, {"message.created", onClaimed}, {"comment.created", onFollowed}, {"message.answered", authorReply},
	} {
		if topics := f.Destinations(t, reached.eventType, reached.id); !slices.Contains(topics, topic) {
			t.Fatalf("the %s of %s reached %v, want the session's own topic", reached.eventType, reached.id, topics)
		}
	}
	for _, sent := range []struct{ eventType, id string }{{"message.created", roleRoot}, {"message.answered", roleReply}} {
		if topics := f.Destinations(t, sent.eventType, sent.id); slices.Contains(topics, topic) {
			t.Fatalf("the %s of %s, sent to %s, reached %v, want no copy on the session's own topic", sent.eventType, sent.id, toRole, topics)
		}
	}
	if topics := f.Destinations(t, "message.created", bothSources); slices.Contains(topics, topic) {
		t.Fatalf("the message sent to the session reached %v, want no copy on the session's own topic", topics)
	}
	if tag, err := f.Database.Pool.Exec(context.Background(), `
		update event_delivery_state set published_destinations = published_destinations || $2::text
		where id in (select id from events where type = 'message.created' and payload->>'id' = $1)
	`, bothSources, topic); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the session's topic to message %s's destinations: %v %v", bothSources, tag, err)
	}
	f.PublishedRecipient(t, "message.created", bothSources, apitest.AnswersSession)
	unavailable.Store(true)
	send := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
		map[string]any{"body": "Are you there?", "delivery": "btw"}, "alice")
	send.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilitySendAtCommit)
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, send)
	if response.Code != http.StatusCreated {
		t.Fatalf("send a message no listener takes: status=%d body=%s", response.Code, response.Body.String())
	}
	undelivered := apitest.DecodeBody[model.Message](t, response).ID
	cases["a direct Send no listener took yet"] = targetedCase{ID: undelivered, Targeted: true}
	requirePending := func(when string) {
		t.Helper()
		var delivery, intent string
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select d.state, i.state from message_deliveries d
			join delivery_intents i on i.post_id = d.message_id and i.attempt = d.attempt
			where d.message_id = $1
		`, undelivered).Scan(&delivery, &intent); err != nil || delivery != model.DeliveryStatePending || intent != model.IntentPending {
			t.Fatalf("%s, the message no listener took has its delivery %q and its intent %q (%v), want both pending", when, delivery, intent, err)
		}
	}
	requirePending("before the reads")

	for _, version := range []int{1, 2} {
		path := fmt.Sprintf("/api/v%d/agents/%s/answers?command_outcomes=true", version, apitest.AnswersSession)
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		listed := apitest.DecodeBody[struct {
			Items []json.RawMessage `json:"items"`
		}](t, response).Items
		items := map[string]model.SessionAnswer{}
		members := map[string]map[string]json.RawMessage{}
		for _, raw := range listed {
			var item model.SessionAnswer
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &item); err != nil {
				t.Fatalf("GET %s: decode item %s: %v", path, raw, err)
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("GET %s: decode item %s: %v", path, raw, err)
			}
			items[item.ID], members[item.ID] = item, wire
		}
		if len(listed) != len(cases) || len(items) != len(cases) {
			t.Errorf("GET %s listed %d items, %d of them distinct, want each of the %d cases once: %s",
				path, len(listed), len(items), len(cases), response.Body)
		}
		for name, want := range cases {
			item, ok := items[want.ID]
			if !ok {
				t.Errorf("GET %s: %s (%s) is not listed", path, name, want.ID)
				continue
			}
			if item.Targeted != want.Targeted || item.CommandOutcome != want.Outcome {
				t.Errorf("GET %s: %s is targeted %t with outcome %q, want targeted %t with outcome %q",
					path, name, item.Targeted, item.CommandOutcome, want.Targeted, want.Outcome)
			}
			if value, sent := members[want.ID]["targeted"]; sent != want.Targeted || (sent && string(value) != "true") {
				t.Errorf("GET %s: %s sends targeted %s (present %t), want it present only as true", path, name, value, sent)
			}
		}
	}
	requirePending("after the reads")
	other := f.List(t, apitest.AnswersOther, "").Items
	if !slices.ContainsFunc(other, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.ID == copies[apitest.AnswersOther] && item.Targeted
	}) {
		t.Errorf("%s's list %+v does not hold its broadcast copy %s marked targeted", apitest.AnswersOther, other, copies[apitest.AnswersOther])
	}
	for _, item := range other {
		if item.ID != copies[apitest.AnswersOther] && item.Targeted {
			t.Errorf("%s's list marks %s targeted, want only its broadcast copy %s marked", apitest.AnswersOther, item.ID, copies[apitest.AnswersOther])
		}
		for name, sent := range cases {
			if sent.Targeted && sent.ID == item.ID {
				t.Errorf("%s's list holds %s (%s), which was sent to %s", apitest.AnswersOther, name, item.ID, apitest.AnswersSession)
			}
		}
	}
}

func TestSessionAnswersListsAPersonsReplyToTheSessionsMessage(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Message(t, map[string]any{"body": "The deploy is blocked on review."}, apitest.AnswersSession)
	reply := f.Message(t, map[string]any{"body": "I will review it now.", "in_reply_to": root}, "alice")
	f.PublishOutbox(t)
	if topics := f.Destinations(t, "message.answered", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(apitest.AnswersSession)) {
		t.Fatalf("the reply reached %v, want the session's own topic", topics)
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != reply || item.Kind != model.SessionAnswerKindMessage || item.Relation != model.SessionAnswerRelationRepliedToYourMessage || item.Text != "I will review it now." {
		t.Fatalf("item = %+v, want alice's reply %s", item, reply)
	}
	f.IssuePlace(t, item, "message")
}

func TestSessionAnswersLeavesOutAnAgentsCommentToTheSession(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	reply := f.Comment(t, map[string]any{"body": "Postgres, I would say.", "ask_id": askID}, apitest.AnswersOther)
	f.PublishOutbox(t)
	if topics := f.Destinations(t, "comment.created", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(apitest.AnswersSession)) {
		t.Fatalf("the agent's reply reached %v, want the session's own topic", topics)
	}
	f.Empty(t, apitest.AnswersSession)
}

func TestSessionAnswersLeavesOutAnEventDeliveredToAnotherSession(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersOther, "Which database backs the queue?")
	f.Answer(t, askID, []string{"Postgres"}, "Postgres.", nil)
	f.PublishOutbox(t)

	f.Empty(t, apitest.AnswersSession)
	if item := f.Only(t, apitest.AnswersOther); item.ID != askID {
		t.Fatalf("the other session's item = %+v, want the answer to its ask %s", item, askID)
	}
}

func TestSessionAnswersLeavesOutADeliveryToARoleRoute(t *testing.T) {
	t.Parallel()
	inBothRecordings(t, func(t *testing.T, f *testserver.AnswersFixture) {
		f.Route(t, "role:reviewer")
		comment := f.Comment(t, map[string]any{"body": "Reviewers, please look."}, "alice")
		f.PublishOutbox(t)
		topics := f.Destinations(t, "comment.created", comment)
		if !slices.Contains(topics, subjectnamestest.RoleTopic("reviewer")) {
			t.Fatalf("the comment reached %v, want the role's topic", topics)
		}
		for _, topic := range topics {
			if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
				t.Fatalf("the comment reached a session's own topic %s", topic)
			}
		}
		f.Empty(t, apitest.AnswersSession)
		f.Empty(t, apitest.AnswersOther)
	})
}

func TestSessionAnswersLeavesOutAnAnswer73HoursOld(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	f := newAnswersFixtureOn(t, clocktest.New(now))
	old := f.Ask(t, apitest.AnswersSession, "Old question?")
	recent := f.Ask(t, apitest.AnswersSession, "Recent question?")
	f.Answer(t, old, nil, "Old answer.", nil)
	f.Answer(t, recent, nil, "Recent answer.", nil)
	f.PublishOutbox(t)
	for askID, age := range map[string]time.Duration{old: 73 * time.Hour, recent: 71 * time.Hour} {
		at := now.Add(-age)
		stamp := at.Format(time.RFC3339Nano)
		if _, err := f.Database.Pool.Exec(context.Background(), `
			update asks set answer = jsonb_set(answer, '{at}', to_jsonb($2::text)) where id = $1
		`, askID, stamp); err != nil {
			t.Fatalf("age ask %s: %v", askID, err)
		}
		held, err := f.Database.Pool.Exec(context.Background(), `
			update graph_tuples set to_id = $2 where from_kind = $3 and from_id = $1 and kind = $4 and to_kind = $5 and asserted
		`, askID, stamp, graphstore.KindAsk, graphstore.TupleAnsweredAt, graphstore.KindValue)
		if err != nil || held.RowsAffected() != 1 {
			t.Fatalf("age the answer that the node of ask %s holds: %d rows (%v), want one", askID, held.RowsAffected(), err)
		}
		aged, err := f.Database.Pool.Exec(context.Background(), `
			with aged as (
				update events set created_at = $2, payload = jsonb_set(payload, '{answer,at}', to_jsonb($3::text))
				where type = 'ask.answered' and payload->>'id' = $1
				returning id
			)
			update event_recipients set event_at = $2 where event_id in (select id from aged)
		`, askID, at, stamp)
		if err != nil || aged.RowsAffected() == 0 {
			t.Fatalf("age ask %s's answer event and its rows: %d rows (%v), want the asker's row at least", askID, aged.RowsAffected(), err)
		}
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != recent || item.Text != "Recent answer." || !item.At.Equal(now.Add(-71*time.Hour)) {
		t.Fatalf("item = %+v, want the 71-hour-old answer alone", item)
	}
}

func TestSessionAnswersListsAnEditedCommentAtItsCurrentBody(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	reply := f.Comment(t, map[string]any{"body": "Use SQLite.", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	if edited := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/comments/"+reply, map[string]any{"body": "Use Postgres."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != reply || item.Text != "Use Postgres." {
		t.Fatalf("item = %+v, want the comment's current body", item)
	}
	if item.EditedAt == nil || item.EditedAt.Before(item.At) {
		t.Fatalf("item edited_at = %v, want the edit's time, after %s", item.EditedAt, item.At)
	}
}

// A reply in the session's ask's thread that mentions the session would reach it twice, by the
// mention and as the ask's follower; the outbox leaves the follower copy to the delivered mention,
// and the list holds the reply once, as a reply on the session's own ask, which outranks the
// mention.
func TestSessionAnswersLeavesAFollowersReplyToTheDeliveredMentionAndListsItOnce(t *testing.T) {
	t.Parallel()
	inBothRecordings(t, func(t *testing.T, f *testserver.AnswersFixture) {
		askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
		reply := f.Comment(t, map[string]any{
			"body": "@answers, Postgres.", "ask_id": askID, "mentions": []map[string]any{{"target": "session:" + apitest.AnswersSession}},
		}, "alice")
		f.PublishOutbox(t)
		if !f.SentCommentDelivery(t, reply, apitest.AnswersSession) {
			t.Fatal("the mention was not delivered to the session")
		}
		if topics := f.Destinations(t, "comment.created", reply); slices.Contains(topics, contracts.LegacyAgentSubject(apitest.AnswersSession)) {
			t.Fatalf("the reply reached %v, want the follower copy left to the delivered mention", topics)
		}

		item := f.Only(t, apitest.AnswersSession)
		if item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk || item.Ask == nil || item.Ask.ID != askID {
			t.Fatalf("item = %+v, want the reply once, as a reply on the session's own ask", item)
		}
	})
}

// One comment both sources hold, the row recorded for the session (the route) and a sent
// mention delivery to the session (the mention), is listed once. It happens wherever a comment
// mentions the session its issue is routed to.
func TestSessionAnswersListsACommentBothTheRouteAndAMentionHoldOnce(t *testing.T) {
	t.Parallel()
	inBothRecordings(t, func(t *testing.T, f *testserver.AnswersFixture) {
		f.Route(t, "session:"+apitest.AnswersSession)
		comment := f.Comment(t, map[string]any{
			"body": "@answers, the queue is yours.", "mentions": []map[string]any{{"target": "session:" + apitest.AnswersSession}},
		}, "alice")
		if !f.SentCommentDelivery(t, comment, apitest.AnswersSession) {
			t.Fatal("the mention was not delivered to the session")
		}
		f.PublishOutbox(t)
		f.SetCommentDelivery(t, comment, apitest.AnswersSession, "failed")
		putBack, err := f.Database.Pool.Exec(context.Background(), `
		update event_delivery_state set published_at = null, published_destinations = '{}', next_attempt_at = now()
		where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)
	`, comment)
		if err != nil || putBack.RowsAffected() != 1 {
			t.Fatalf("put the comment's event back as it stood before its publish: %d rows (%v), want 1", putBack.RowsAffected(), err)
		}
		if _, err := f.Database.Pool.Exec(context.Background(), `select pg_notify($1, '')`, events.EventsChannel); err != nil {
			t.Fatalf("wake the outbox for the event put back: %v", err)
		}
		f.PublishOutbox(t)
		if !slices.Contains(f.Destinations(t, "comment.created", comment), contracts.LegacyAgentSubject(apitest.AnswersSession)) {
			t.Fatal("the route copy did not reach the session's topic")
		}
		f.SetCommentDelivery(t, comment, apitest.AnswersSession, "sent")

		item := f.Only(t, apitest.AnswersSession)
		if item.ID != comment || item.Relation != model.SessionAnswerRelationMentionedYou || item.Text != "@answers, the queue is yours." {
			t.Fatalf("item = %+v, want the comment %s once, as a mention", item, comment)
		}
	})
}

func TestSessionAnswersListsNewestFirst(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	f.Answer(t, askID, []string{"Postgres"}, "", nil)
	reply := f.Comment(t, map[string]any{"body": "And the pool size is 4.", "ask_id": askID}, "alice")
	message := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Ship it.", "delivery": "btw"}, "alice")
	f.PublishOutbox(t)

	listed := f.List(t, apitest.AnswersSession, "")
	ids := []string{}
	for _, item := range listed.Items {
		ids = append(ids, item.ID)
	}
	if want := []string{message, reply, askID}; !slices.Equal(ids, want) {
		t.Fatalf("order = %v, want %v (newest first)", ids, want)
	}
	for index := 1; index < len(listed.Items); index++ {
		if !listed.Items[index-1].At.After(listed.Items[index].At) {
			t.Fatalf("items %d and %d are not newest first: %s, %s", index-1, index, listed.Items[index-1].At, listed.Items[index].At)
		}
	}
	if answer := listed.Items[2]; answer.Text != "" || !slices.Equal(answer.Selected, []string{"Postgres"}) {
		t.Fatalf("an answer that chose options only = %+v, want empty text and its option", answer)
	}
}

func TestSessionAnswersMaxCharsStopsAfterTheCrossingItem(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	bodies := []string{"0123456789", "abcdefghij", "😀😀😀😀😀"}
	ids := make([]string, len(bodies))
	for index, body := range bodies {
		ids[index] = f.Direct(t, apitest.AnswersSession, map[string]any{"body": body, "delivery": "btw"}, "alice")
	}
	newest := []string{ids[2], ids[1], ids[0]}
	for _, test := range []struct {
		maxChars string
		want     []string
	}{
		{"5", newest[:1]},
		{"10", newest[:2]},
		{"15", newest[:2]},
		{"20", newest},
		{"100000", newest},
	} {
		listed := f.List(t, apitest.AnswersSession, "?max_chars="+test.maxChars)
		ids := []string{}
		for _, item := range listed.Items {
			ids = append(ids, item.ID)
		}
		if listed.Total != 3 || !slices.Equal(ids, test.want) {
			t.Fatalf("max_chars=%s: total=%d items=%v, want total 3 and %v", test.maxChars, listed.Total, ids, test.want)
		}
	}
	for _, query := range []string{"?max_chars=0", "?max_chars=100001", "?max_chars=ten", "?max_chars=5&max_chars=6"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+apitest.AnswersSession+"/answers"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
			t.Fatalf("%s: status=%d body=%s, want 400 INVALID_QUERY", query, response.Code, response.Body.String())
		}
	}
}

// max_chars bounds every word the list serves, and a decline serves two: the person's note and
// the sentences Dispatch wrote beside it, which are about 200 units and the whole of a decline
// written with no note. A window that holds less than those sentences stops after the decline,
// so a caller asking for a few hundred characters of declines is answered with what it asked
// for and not with thousands.
func TestSessionAnswersMaxCharsCountsTheWordsADeclineServes(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	older := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "0123456789", "delivery": "btw"}, "alice")
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	note := "No."
	f.Decline(t, askID, &note)
	f.PublishOutbox(t)

	words := text.Units16(model.DeclineDispatchWords)
	stopped := f.List(t, apitest.AnswersSession, "?max_chars="+strconv.Itoa(words-1))
	if stopped.Total != 2 || len(stopped.Items) != 1 || stopped.Items[0].ID != askID {
		t.Fatalf("max_chars just under Dispatch's sentences = %+v, want the decline of %s alone out of 2", stopped, askID)
	}
	roomy := f.List(t, apitest.AnswersSession, "?max_chars="+strconv.Itoa(words+text.Units16(note)))
	ids := []string{}
	for _, item := range roomy.Items {
		ids = append(ids, item.ID)
	}
	if !slices.Equal(ids, []string{askID, older}) {
		t.Fatalf("max_chars at the decline's own length = %v, want the decline and the message under it", ids)
	}
}

func TestSessionAnswersRefusesASinceOlderThanSevenDays(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	f := newAnswersFixtureOn(t, fake)
	first := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "First.", "delivery": "btw"}, "alice")
	between := testserver.DatabaseNow(t, f.Database.Pool).UTC()
	second := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Second.", "delivery": "btw"}, "alice")

	now := testserver.DatabaseNow(t, f.Database.Pool).UTC()
	fake.Set(now)
	for _, since := range []string{
		now.Add(-7*24*time.Hour - time.Minute).Format(time.RFC3339),
		now.Add(time.Hour).Format(time.RFC3339),
		"yesterday",
	} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+apitest.AnswersSession+"/answers?since="+since, nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
			t.Fatalf("since=%s: status=%d body=%s, want 400 INVALID_QUERY", since, response.Code, response.Body.String())
		}
	}
	if all := f.List(t, apitest.AnswersSession, "?since="+now.Add(-7*24*time.Hour+time.Minute).Format(time.RFC3339)); all.Total != 2 {
		t.Fatalf("a since just inside 7 days = %+v, want both messages", all)
	}
	stamp := between.Format(time.RFC3339Nano)
	narrowed := f.List(t, apitest.AnswersSession, "?since="+stamp)
	if !narrowed.Since.Equal(between) || narrowed.Total != 1 || narrowed.Items[0].ID != second {
		t.Fatalf("since=%s = %+v, want the second message alone (not %s)", stamp, narrowed, first)
	}
}

func TestSessionAnswersRefusesABadSessionID(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	for _, session := range []string{"bad%20id", "%3Cx%3E", "a%7Cb"} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+session+"/answers", nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_SESSION_ID" {
			t.Fatalf("session %s: status=%d body=%s, want 400 INVALID_SESSION_ID", session, response.Code, response.Body.String())
		}
	}
}

// A person who declines an ask closes it with no answer, and every session the decline reached -
// the asker and every follower - reads it on its own list: an item of its own kind, under a
// relation of its own, at the resolution's own time, carrying the four sentences Dispatch wrote
// and the person's note in parts of their own. No other resolution is listed at all.
func TestTheAnswersListHoldsADeclineForEachSessionItReached(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	const question = "Which database backs the queue?"
	askID := f.Ask(t, apitest.AnswersSession, question)
	f.Comment(t, map[string]any{"body": "Postgres, I would say.", "ask_id": askID}, apitest.AnswersOther)
	const note = "The vendor owns that date; I do not."
	written := note
	declined := f.Decline(t, askID, &written)
	f.PublishOutbox(t)
	topics := f.Destinations(t, "ask.resolved", askID)
	for _, session := range []string{apitest.AnswersSession, apitest.AnswersOther} {
		if !slices.Contains(topics, contracts.LegacyAgentSubject(session)) {
			t.Fatalf("the decline reached %v, want %s's own topic", topics, session)
		}
	}

	item := f.Only(t, apitest.AnswersSession)
	if item.Kind != model.SessionAnswerKindDeclined || item.Relation != model.SessionAnswerRelationDeclinedYourAsk || item.ID != askID {
		t.Fatalf("item = %+v, want the decline of ask %s under a kind and a relation of its own", item, askID)
	}
	if item.Author != answersAliceProven || item.Text != note || item.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("item words = %+v, want alice's note and Dispatch's sentences apart", item)
	}
	if item.Selected != nil || item.Replaced || item.EditedAt != nil {
		t.Fatalf("item = %+v, want no chosen option, no replacement and no edit", item)
	}
	if declined.Resolution == nil || item.At.Sub(declined.Resolution.At).Abs() >= time.Microsecond {
		t.Fatalf("item at = %s, want the resolution's own time %+v", item.At, declined.Resolution)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != question {
		t.Fatalf("item ask = %+v, want the session's whole question", item.Ask)
	}
	f.IssuePlace(t, item, "ask")

	follower := f.Only(t, apitest.AnswersOther)
	if follower.ID != askID || follower.Kind != model.SessionAnswerKindDeclined ||
		follower.Relation != model.SessionAnswerRelationDeclinedYourAsk ||
		follower.Text != note || follower.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("the follower's item = %+v, want the same decline of ask %s", follower, askID)
	}
	f.Empty(t, "session-untouched")
	after := declined.Resolution.At.Add(time.Millisecond).Format(time.RFC3339Nano)
	if later := f.List(t, apitest.AnswersSession, "?since="+after); later.Total != 0 || len(later.Items) != 0 {
		t.Fatalf("since=%s = %+v, want the decline left out", after, later)
	}

	quiet := f.Ask(t, apitest.AnswersSession, "Which region do we ship to first?")
	quietly := f.Decline(t, quiet, nil)
	f.PublishOutbox(t)
	listed := f.List(t, apitest.AnswersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 {
		t.Fatalf("answers = %+v, want both declines", listed)
	}
	if listed.Items[0].ID != quiet || listed.Items[1].ID != askID {
		t.Fatalf("order = %s, %s, want %s before %s", listed.Items[0].ID, listed.Items[1].ID, quiet, askID)
	}
	silent := listed.Items[0]
	if silent.Text != "" || silent.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("a decline with no note = %+v, want Dispatch's sentences and no note", silent)
	}
	if quietly.Resolution == nil || silent.At.Sub(quietly.Resolution.At).Abs() >= time.Microsecond {
		t.Fatalf("item at = %s, want the resolution's own time %+v", silent.At, quietly.Resolution)
	}

	retracted := f.Ask(t, apitest.AnswersSession, "Shall we pause the rollout?")
	f.Comment(t, map[string]any{"body": "I am on it.", "ask_id": retracted}, apitest.AnswersOther)
	if resolved := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+retracted+"/resolve", map[string]any{
		"kind": "retracted", "reason": "I asked it in the room instead.",
	}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("retract ask %s: status=%d body=%s", retracted, resolved.Code, resolved.Body.String())
	}
	withdrawn := f.Ask(t, apitest.AnswersSession, "Which region do we close first?")
	f.Comment(t, map[string]any{"body": "Mine too.", "ask_id": withdrawn}, apitest.AnswersOther)
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
		"status": "done",
	}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", f.Issue, closed.Code, closed.Body.String())
	}
	f.PublishOutbox(t)
	for _, ask := range []string{retracted, withdrawn} {
		if reached := f.Destinations(t, "ask.resolved", ask); !slices.Contains(reached, contracts.LegacyAgentSubject(apitest.AnswersSession)) {
			t.Fatalf("the resolution of ask %s reached %v, want the session's own topic", ask, reached)
		}
	}
	for _, follows := range []struct {
		session string
		want    []string
	}{
		{apitest.AnswersSession, []string{quiet, askID}},
		{apitest.AnswersOther, []string{askID}},
	} {
		listed := f.List(t, follows.session, "")
		ids := []string{}
		for _, item := range listed.Items {
			if item.Kind != model.SessionAnswerKindDeclined {
				t.Fatalf("%s answers hold %+v, want declines alone", follows.session, item)
			}
			ids = append(ids, item.ID)
		}
		if listed.Total != len(follows.want) || !slices.Equal(ids, follows.want) {
			t.Fatalf("%s answers = %v (total %d), want the declines %v and neither the retraction %s nor the withdrawal %s",
				follows.session, ids, listed.Total, follows.want, retracted, withdrawn)
		}
	}
}

const (
	askSessionA = "session-a"
	askSessionB = "session-b"
	askSessionC = "session-c"
	askSessionD = "session-d"
)

func copyAskSessions(t *testing.T, item contracts.Envelope) []string {
	t.Helper()
	var event struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
	}
	sessions, present := apitest.AskSessionsOf(t, event.Payload)
	if !present {
		t.Fatalf("the copy handed on %s carries no ask_sessions: %s", item.Topic, item.Payload)
	}
	return sessions
}

type refusingOutboxPublisher struct {
	*apitest.RecordingOutboxPublisher
	refusedPast int
}

func (p *refusingOutboxPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p *refusingOutboxPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if len(item.Payload) <= p.refusedPast {
		return p.RecordingOutboxPublisher.PublishAsync(item)
	}
	refused := make(chan error, 1)
	refused <- fmt.Errorf("%w: a payload of %d bytes against a maximum of %d", envoybustest.ErrTooLarge, len(item.Payload), p.refusedPast)
	return refused
}

func (p *refusingOutboxPublisher) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return p.PublishAsync(item)
}

func (p *refusingOutboxPublisher) PublishStoredAsync(_ string, item contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return p.PublishAsync(item)
}

type askReplyFixture struct {
	IssueKey string            `json:"issue_key"`
	AskID    string            `json:"ask_id"`
	Sessions map[string]string `json:"sessions"`
	Copies   []askReplyCopy    `json:"copies"`
	StandIn  askReplyStandIn   `json:"stand_in"`
}

type askReplyCopy struct {
	Reply    string             `json:"reply"`
	Reader   *string            `json:"reader"`
	Topic    string             `json:"topic"`
	Relation *string            `json:"relation"`
	Envelope contracts.Envelope `json:"envelope"`
}

type askReplyStandIn struct {
	AskID  string                `json:"ask_id"`
	Owners []string              `json:"owners"`
	Copies []askReplyStandInCopy `json:"copies"`
}

type askReplyStandInCopy struct {
	Reader   string             `json:"reader"`
	Topic    string             `json:"topic"`
	Relation string             `json:"relation"`
	Envelope contracts.Envelope `json:"envelope"`
}

var askReplyRecipientsFixture = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "ask-reply-recipients.json")

// The report's case (dispatch://INFRA-4344): a person's reply in the thread of A's ask, on an issue
// with no route and no claim whose spec B wrote a version of, reaches B by that credit, as it
// reaches A, which asked, and C, which follows the ask, and never D. Every copy names A and C as
// the sessions that own the ask (ask_sessions), and the answers read tells A and C that the reply
// is on their own ask and B only that a person commented on an issue. An asker that left its ask
// is no longer sent a reply as a follower; once it has a reason of its own again (it writes a
// version of the spec too), the reply reaches it and still reads as a reply on its own ask, since
// it wrote the ask.
//
// The same holds for a reply too large for the bus, which the outbox sends each destination as a
// stand-in (payload_omitted) in its place. On a second ask, which seven sessions own, each named
// by a 36-character id, ask_sessions encodes past the 256 bytes a stand-in keeps of any other
// field; every stand-in of a person's reply in its thread still names all seven, and the answers
// read tells each of them that the reply is on its own ask and B, which the reply reaches by its
// credit, that a person commented on an issue.
//
// The test writes the copies it read into packages/contracts/fixtures/ask-reply-recipients.json,
// which envoy-client's ask-reply-recipients.test.ts renders, so the live card is held to the same
// bytes the outbox published. Its shape:
//
//	{
//	  "issue_key": the fixture's issue,
//	  "ask_id":    A's ask,
//	  "sessions":  {"A": ..., "B": ..., "C": ..., "D": ...}, each session's id,
//	  "copies": [{
//	    "reply":    "first" or "third", the reply the copy is of,
//	    "reader":   "A", "B" or "C", the session whose own topic the copy was handed on, or null
//	                on the issue's own topic,
//	    "topic":    the topic the copy was handed on,
//	    "relation": what the reader's answers read calls that reply, or null on the issue's topic,
//	    "envelope": the contracts.Envelope as the outbox handed it to the bus, which is the JSON
//	                renderInbound takes as its raw argument
//	  }, ...],
//	  "stand_in": {
//	    "ask_id": the ask the seven sessions own,
//	    "owners": their ids, as its ask_sessions names them: the asker, then each follower in
//	              the order it joined,
//	    "copies": [{
//	      "reader":   the id of the session whose own topic the stand-in was handed on: each
//	                  owner's, then B's,
//	      "topic":    that topic,
//	      "relation": what the reader's answers read calls the reply,
//	      "envelope": the stand-in as the outbox handed it to the bus, as above
//	    }, ...]
//	  }
//	}
//
// The copies are the first reply's on A's, B's, C's and the issue's topics, then the third
// reply's on A's. Every value that differs between runs is a placeholder of its own form
// (normalizeAskReplyFixture), the same one wherever the value recurs, so each ask_id is the id the
// envelopes carry; the session ids are constants and stand as they are, which is why no owner's
// id has a uuid's shape.
// `go test ./internal/dispatch/api -run '^TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers$' -update`
// rewrites it.
// If this test fails because it is brittle, delete it.
func TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers(t *testing.T) {
	t.Parallel()
	published := &refusingOutboxPublisher{RecordingOutboxPublisher: &apitest.RecordingOutboxPublisher{}, refusedPast: 4096}
	f := testserver.NewAnswersFixtureThrough(t, published)
	f.Credit(t, apitest.AnswersActor(askSessionB))
	const question = "Which database backs the queue?"
	askID := f.Ask(t, askSessionA, question)
	f.Follow(t, http.MethodPut, askID, askSessionC)
	owners := []string{askSessionA, askSessionC}
	topicOf := contracts.LegacyAgentSubject
	issueTopic := contracts.DispatchIssueSubject("ANS", f.Issue, "comment.created")

	first := f.Comment(t, map[string]any{"body": "Which pool size do you need?", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	reached := f.Destinations(t, "comment.created", first)
	for _, session := range []string{askSessionA, askSessionB, askSessionC} {
		if !slices.Contains(reached, topicOf(session)) {
			t.Fatalf("the first reply reached %v, want %s's own topic", reached, session)
		}
	}
	if slices.Contains(reached, topicOf(askSessionD)) {
		t.Fatalf("the first reply reached %v, want nothing of %s, which has no reason to hear of it", reached, askSessionD)
	}
	firstCopies := published.CopiesOf(t, "comment.created", first)
	for _, topic := range []string{topicOf(askSessionA), topicOf(askSessionB), topicOf(askSessionC), issueTopic} {
		handed, ok := firstCopies[topic]
		if !ok {
			t.Fatalf("the first reply was handed on no copy of %s", topic)
		}
		if got := copyAskSessions(t, handed); !slices.Equal(got, owners) {
			t.Fatalf("the first reply's copy on %s names %v as the ask's own sessions, want %v", topic, got, owners)
		}
	}
	relations := map[string]string{}
	for _, session := range []string{askSessionA, askSessionC} {
		item := f.Only(t, session)
		if item.ID != first || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk ||
			item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != question {
			t.Fatalf("%s's item = %+v, want the first reply %s on its own ask %s", session, item, first, askID)
		}
		relations[session] = item.Relation
	}
	credited := f.Only(t, askSessionB)
	if credited.ID != first || credited.Relation != model.SessionAnswerRelationCommentedOnIssue ||
		credited.Ask == nil || credited.Ask.ID != askID || credited.Ask.Question != question {
		t.Fatalf("%s's item = %+v, want the first reply %s as a comment on the issue, in ask %s", askSessionB, credited, first, askID)
	}
	relations[askSessionB] = credited.Relation
	f.Empty(t, askSessionD)

	f.Follow(t, http.MethodDelete, askID, askSessionA)
	second := f.Comment(t, map[string]any{"body": "Or is the default enough?", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	reached = f.Destinations(t, "comment.created", second)
	if slices.Contains(reached, topicOf(askSessionA)) {
		t.Fatalf("the second reply reached %v, want nothing of %s, which left its ask", reached, askSessionA)
	}
	if _, handed := published.CopiesOf(t, "comment.created", second)[topicOf(askSessionA)]; handed {
		t.Fatalf("the second reply was handed on %s's own topic after it left its ask", askSessionA)
	}
	if item := f.Only(t, askSessionA); item.ID != first {
		t.Fatalf("%s's item = %+v, want the first reply %s alone", askSessionA, item, first)
	}
	for _, reader := range []struct{ session, relation string }{
		{askSessionB, model.SessionAnswerRelationCommentedOnIssue},
		{askSessionC, model.SessionAnswerRelationRepliedOnYourAsk},
	} {
		if !slices.Contains(reached, topicOf(reader.session)) {
			t.Fatalf("the second reply reached %v, want %s's own topic", reached, reader.session)
		}
		listed := f.ListInBoth(t, reader.session)
		if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != second || listed.Items[1].ID != first {
			t.Fatalf("%s's answers = %+v, want the second reply then the first", reader.session, listed)
		}
		if item := listed.Items[0]; item.Relation != reader.relation || item.Ask == nil || item.Ask.ID != askID {
			t.Fatalf("%s's item = %+v, want the second reply as %s, in ask %s", reader.session, item, reader.relation, askID)
		}
	}

	f.Credit(t, apitest.AnswersActor(askSessionA))
	third := f.Comment(t, map[string]any{"body": "Four connections will do.", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	if reached := f.Destinations(t, "comment.created", third); !slices.Contains(reached, topicOf(askSessionA)) {
		t.Fatalf("the third reply reached %v, want %s's own topic by its credit on the spec", reached, askSessionA)
	}
	thirdCopy, handed := published.CopiesOf(t, "comment.created", third)[topicOf(askSessionA)]
	if !handed {
		t.Fatalf("the third reply was handed on no copy of %s's own topic", askSessionA)
	}
	if got := copyAskSessions(t, thirdCopy); !slices.Equal(got, owners) {
		t.Fatalf("the third reply's copy names %v as the ask's own sessions, want %v: %s wrote the ask", got, owners, askSessionA)
	}
	listed := f.ListInBoth(t, askSessionA)
	if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != third || listed.Items[1].ID != first {
		t.Fatalf("%s's answers = %+v, want the third reply then the first", askSessionA, listed)
	}
	returned := listed.Items[0]
	if returned.Relation != model.SessionAnswerRelationRepliedOnYourAsk || returned.Ask == nil || returned.Ask.ID != askID {
		t.Fatalf("%s's item = %+v, want the third reply on its own ask %s", askSessionA, returned, askID)
	}

	f.Empty(t, askSessionD)
	if handed := published.HandedOn(topicOf(askSessionD)); len(handed) != 0 {
		t.Fatalf("%s's own topic was handed %d envelopes, want none", askSessionD, len(handed))
	}

	standInOwners := make([]string, 7)
	for i := range standInOwners {
		standInOwners[i] = fmt.Sprintf("session-owner-of-the-stand-in-ask-%02d", i+1)
		if len(standInOwners[i]) != 36 {
			t.Fatalf("owner %q is %d characters, want 36", standInOwners[i], len(standInOwners[i]))
		}
	}
	if encoded, err := json.Marshal(standInOwners); err != nil || len(encoded) <= 256 {
		t.Fatalf("the %d owners' ids encode to %d bytes (%v), want more than the 256 a stand-in keeps of another field",
			len(standInOwners), len(encoded), err)
	}
	const standInQuestion = "Which region do we ship to first?"
	standInAskID := f.Ask(t, standInOwners[0], standInQuestion)
	for _, follower := range standInOwners[1:] {
		f.Follow(t, http.MethodPut, standInAskID, follower)
	}
	standInBody := strings.Repeat("Ship to the region whose queue is nearest. ", 150)
	if len(standInBody) <= published.refusedPast {
		t.Fatalf("a body of %d bytes fits the publisher's %d, so its event is not refused", len(standInBody), published.refusedPast)
	}
	standInReply := f.Comment(t, map[string]any{"body": standInBody, "ask_id": standInAskID}, "alice")
	f.PublishOutbox(t)
	standInHanded := published.CopiesOf(t, "comment.created", standInReply)
	var standInCopies []askReplyStandInCopy
	for _, reader := range append(slices.Clone(standInOwners), askSessionB) {
		want := model.SessionAnswerRelationRepliedOnYourAsk
		if reader == askSessionB {
			want = model.SessionAnswerRelationCommentedOnIssue
		}
		topic := topicOf(reader)
		handed, ok := standInHanded[topic]
		if !ok {
			t.Fatalf("the long reply was handed on no copy of %s's own topic", reader)
		}
		var event struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(handed.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", topic, err)
		}
		if _, body := event.Payload["body"]; event.Payload["payload_omitted"] != true || body {
			t.Fatalf("the long reply's copy on %s is no stand-in: payload_omitted %v, body kept %t",
				topic, event.Payload["payload_omitted"], body)
		}
		if got := copyAskSessions(t, handed); !slices.Equal(got, standInOwners) {
			t.Fatalf("the stand-in on %s names %v as the ask's own sessions, want all %d: %v", topic, got, len(standInOwners), standInOwners)
		}
		listed := f.List(t, reader, "")
		index := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == standInReply })
		if index < 0 {
			t.Fatalf("%s's answers = %+v, want the long reply %s among them", reader, listed, standInReply)
		}
		if item := listed.Items[index]; item.Relation != want || item.Ask == nil || item.Ask.ID != standInAskID || item.Ask.Question != standInQuestion {
			t.Fatalf("%s's item = %+v, want the long reply as %s, in ask %s", reader, item, want, standInAskID)
		}
		standInCopies = append(standInCopies, askReplyStandInCopy{Reader: reader, Topic: topic, Relation: want, Envelope: handed})
	}

	fixture := askReplyFixture{
		IssueKey: f.Issue,
		AskID:    askID,
		Sessions: map[string]string{"A": askSessionA, "B": askSessionB, "C": askSessionC, "D": askSessionD},
		StandIn:  askReplyStandIn{AskID: standInAskID, Owners: standInOwners, Copies: standInCopies},
	}
	for _, reader := range []struct{ name, session string }{{"A", askSessionA}, {"B", askSessionB}, {"C", askSessionC}} {
		topic := topicOf(reader.session)
		fixture.Copies = append(fixture.Copies, askReplyCopy{
			Reply: "first", Reader: new(reader.name), Topic: topic, Relation: new(relations[reader.session]), Envelope: firstCopies[topic],
		})
	}
	fixture.Copies = append(fixture.Copies,
		askReplyCopy{Reply: "first", Topic: issueTopic, Envelope: firstCopies[issueTopic]},
		askReplyCopy{Reply: "third", Reader: new("A"), Topic: topicOf(askSessionA), Relation: new(returned.Relation), Envelope: thirdCopy},
	)
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	got := apitest.NormalizeAskReplyFixture(append(encoded, '\n'))
	if *apitest.UpdateFixtures {
		if err := os.WriteFile(askReplyRecipientsFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", askReplyRecipientsFixture)
		return
	}
	const rewrite = "go test ./internal/dispatch/api -run '^TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers$' -update"
	want, err := os.ReadFile(askReplyRecipientsFixture)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", askReplyRecipientsFixture, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the copies this run published; when the change is meant, rewrite it with %s:\n%s",
			askReplyRecipientsFixture, rewrite, got)
	}
}

// An answer and a decline of A's asks reach B too, by the issue's route, but only A, which asked,
// and C, which follows both asks, read them as their own: answered_your_ask, and declined_your_ask
// with the words Dispatch wrote for the asking agent beside the person's note. B reads
// answered_an_ask, and declined_an_ask with the person's note alone: those words tell the asker
// to decide its next step, and B asked nothing.
func TestAnAnswerAndADeclineAreTheSessionsOwnOnlyForItsAskerAndFollowers(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+askSessionB)
	answeredID := f.Ask(t, askSessionA, "Which database backs the queue?")
	declinedID := f.Ask(t, askSessionA, "Which region do we ship to first?")
	for _, askID := range []string{answeredID, declinedID} {
		f.Follow(t, http.MethodPut, askID, askSessionC)
	}
	f.Answer(t, answeredID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	const note = "The vendor owns that date; I do not."
	written := note
	f.Decline(t, declinedID, &written)
	f.PublishOutbox(t)
	if reached := f.Destinations(t, "ask.answered", answeredID); !slices.Contains(reached, contracts.LegacyAgentSubject(askSessionB)) {
		t.Fatalf("the answer reached %v, want %s's own topic by the issue's route", reached, askSessionB)
	}
	if reached := f.Destinations(t, "ask.resolved", declinedID); !slices.Contains(reached, contracts.LegacyAgentSubject(askSessionB)) {
		t.Fatalf("the decline reached %v, want %s's own topic by the issue's route", reached, askSessionB)
	}

	for _, reader := range []struct {
		session, answered, declined, words string
	}{
		{askSessionA, model.SessionAnswerRelationAnsweredYourAsk, model.SessionAnswerRelationDeclinedYourAsk, model.DeclineDispatchWords},
		{askSessionC, model.SessionAnswerRelationAnsweredYourAsk, model.SessionAnswerRelationDeclinedYourAsk, model.DeclineDispatchWords},
		{askSessionB, model.SessionAnswerRelationAnsweredAnAsk, model.SessionAnswerRelationDeclinedAnAsk, ""},
	} {
		listed := f.ListInBoth(t, reader.session)
		if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != declinedID || listed.Items[1].ID != answeredID {
			t.Fatalf("%s's answers = %+v, want the decline of %s then the answer to %s", reader.session, listed, declinedID, answeredID)
		}
		declined, answered := listed.Items[0], listed.Items[1]
		if answered.Kind != model.SessionAnswerKindAnswer || answered.Relation != reader.answered ||
			answered.Text != "Postgres, for the pool." || answered.DispatchWords != "" || answered.Ask == nil || answered.Ask.ID != answeredID {
			t.Errorf("%s's answer item = kind %s, relation %s, text %q, dispatch_words %q, ask %+v; want the answer to %s as %s, with no dispatch_words",
				reader.session, answered.Kind, answered.Relation, answered.Text, answered.DispatchWords, answered.Ask, answeredID, reader.answered)
		}
		if declined.Kind != model.SessionAnswerKindDeclined || declined.Relation != reader.declined ||
			declined.Text != note || declined.DispatchWords != reader.words || declined.Ask == nil || declined.Ask.ID != declinedID {
			t.Errorf("%s's decline item = kind %s, relation %s, text %q, dispatch_words %q, ask %+v; want the decline of %s as %s, with the note and dispatch_words %q",
				reader.session, declined.Kind, declined.Relation, declined.Text, declined.DispatchWords, declined.Ask, declinedID, reader.declined, reader.words)
		}
	}
}

// A post's own write lists its mention of the session from the write's commit, before any relay
// takes the delivery: on a server that runs no relay, so each delivery stays pending, a comment
// whose create mentions the session and a comment whose edit adds that mention each commit a
// pending attempt and a delivery intent that names the write's event and shares its created_at
// (sessionanswers' ownWrite). The full read lists each comment as a mention from that write, the
// first after read from a cursor taken before the write names it changed, and the after read that
// follows names nothing.
func TestAPostsOwnWriteListsItsPendingMentionFromItsCommit(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, `[
		{"session_id":"`+apitest.AnswersSession+`","title":"Answers","capabilities":["aside","btw","steer"],"last_seen":200}
	]`)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "ANS", "Session answers", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: handler, Database: database, Deps: deps, Served: served, Issue: issue.Key, Title: "Session answers"}
	target := "session:" + apitest.AnswersSession
	requireListedFromItsWrite := func(t *testing.T, cursor, id, eventType string) {
		t.Helper()
		var pending, ownWrite bool
		if err := database.Pool.QueryRow(t.Context(), `
			select i.state = 'pending' and d.state = 'pending', e.type = $3 and e.created_at = i.created_at
			from delivery_intents i
			join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			join events e on e.id = i.event_id
			where i.post_id = $1 and i.target = $2
		`, id, target, eventType).Scan(&pending, &ownWrite); err != nil {
			t.Fatalf("read the delivery intent of comment %s: %v", id, err)
		}
		if !pending || !ownWrite {
			t.Fatalf("comment %s's intent and attempt are pending=%t, and its intent names its %s, created with it=%t; want both",
				id, pending, eventType, ownWrite)
		}
		listed := f.List(t, apitest.AnswersSession, "")
		if !slices.ContainsFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
			return item.ID == id && item.Relation == model.SessionAnswerRelationMentionedYou
		}) {
			t.Fatalf("the full read lists %+v, want comment %s as %s", listed.Items, id, model.SessionAnswerRelationMentionedYou)
		}
		first := f.ChangesAfter(t, apitest.AnswersSession, cursor)
		if len(first.Changed) != 1 || first.Changed[0].ID != id || len(first.Removed) != 0 {
			t.Fatalf("the after read names %+v changed and %v removed, want only comment %s changed", first.Changed, first.Removed, id)
		}
		if idle := f.ChangesAfter(t, apitest.AnswersSession, first.Cursor); len(idle.Changed) != 0 || len(idle.Removed) != 0 {
			t.Fatalf("the idle after read names %+v changed and %v removed, want nothing", idle.Changed, idle.Removed)
		}
	}

	cursor := f.List(t, apitest.AnswersSession, "").Cursor
	created := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "The queue needs an index.", "mentions": []map[string]any{{"target": target}},
	}, "alice")
	requireListedFromItsWrite(t, cursor, created, "comment.created")

	edited := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "The pool needs a resize."}, "alice")
	cursor = f.List(t, apitest.AnswersSession, "").Cursor
	f.Write(t, http.MethodPatch, "/api/v1/comments/"+edited, map[string]any{
		"body": "The pool needs a resize, [session](dispatch://agent/" + apitest.AnswersSession + ").",
	}, "alice")
	requireListedFromItsWrite(t, cursor, edited, "comment.edited")
}
