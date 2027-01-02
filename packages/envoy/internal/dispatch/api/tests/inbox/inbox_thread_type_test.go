//go:build testhooks

package inbox_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type threadTypeSeed struct {
	*testserver.OwnDismissFixture
	question, approval, decision, comment, message, agent string
}

func seedThreadTypes(t *testing.T) threadTypeSeed {
	t.Helper()
	f := testserver.NewOwnDismissFixture(t)
	seed := threadTypeSeed{OwnDismissFixture: f}
	seed.question = f.CreateAsk(t, "bob", "v1").ID
	f.SeedAskWithReaderThread(t, f.Issue, seed.question)

	reviewed := apitest.CreateInteractionIssue(t, f.Handler, "TYPE", "A reviewed spec", "A spec")
	apitest.AssignIssue(t, f.Handler, reviewed.Key, "bob")
	seed.approval = apitest.RequestApproval(t, f.Handler, reviewed.PrimaryArtifactID).ID
	f.SeedAskWithReaderThread(t, reviewed.Key, seed.approval)

	seed.decision = f.CreateAsk(t, "bob", "v1").ID
	facts.ExecItems(t, f.Database.Pool,
		`update asks set block_id = 'ask-1', block_artifact_id = $2 where id = $1`,
		seed.decision, reviewed.PrimaryArtifactID)
	f.SeedAskWithReaderThread(t, f.Issue, seed.decision)

	comments := "/api/v1/issues/" + f.Issue + "/comments"
	root := apitest.OwnDismissComment(t, f.Handler, comments, map[string]any{"body": "Ready to merge?"}, "alice")
	apitest.OwnDismissComment(t, f.Handler, comments, map[string]any{"body": "Checks passed.", "reply_to": root.ID}, "bob")
	seed.comment = root.ID

	messages := "/api/v1/issues/" + f.Issue + "/messages"
	message := apitest.OwnDismissMessage(t, f.Handler, messages, map[string]any{"body": "Is the deploy window open?"}, "alice")
	apitest.OwnDismissMessage(t, f.Handler, messages, map[string]any{"body": "Until six.", "in_reply_to": message.ID}, "bob")
	seed.message = message.ID

	agent, _ := apitest.AgentThread(t, f.Handler, "btw", "Can you look at the build?", "Looking now.")
	seed.agent = agent.ID
	return seed
}

func (seed threadTypeSeed) wantTypes() map[string][2]string {
	return map[string][2]string{
		seed.question: {"ask", "question"},
		seed.approval: {"ask", "approval"},
		seed.decision: {"ask", "decision"},
		seed.comment:  {"comment", ""},
		seed.message:  {"comment", ""},
		seed.agent:    {"agent", ""},
	}
}

func TestAThreadRowCarriesTheTypeOfTheItemItsThreadStartsFrom(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	want := seed.wantTypes()
	read := func(state string) {
		t.Helper()
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			got := map[string][2]string{}
			for _, row := range apitest.ThreadRowsOf(t, seed.Handler, route, state) {
				got[row.ThreadID] = [2]string{row.Kind, row.AskType}
			}
			for thread, types := range want {
				if got[thread] != types {
					t.Errorf("%s?state=%s: thread %s is %q with ask type %q, want %q with %q",
						route, state, thread, got[thread][0], got[thread][1], types[0], types[1])
				}
			}
		}
	}
	read(inbox.MyRepliesStateInboxForTest)
	rows := []string{inbox.InboxDismissAgentPrefixForTest + seed.agent}
	for _, thread := range []string{seed.question, seed.approval, seed.decision, seed.comment, seed.message} {
		rows = append(rows, inbox.InboxDismissReplyPrefixForTest+thread)
	}
	if got := testserver.DismissRows(t, seed.Handler, seed.Database, "alice", rows...); got != len(rows) {
		t.Fatalf("dismissed %d threads, want %d", got, len(rows))
	}
	read(inbox.MyRepliesStateDismissedForTest)
}

const (
	inboxReadByTypeRoute    = "/api/v1/me/inbox/read-by-type"
	inboxDismissByTypeRoute = "/api/v1/me/inbox/dismiss-by-type"
)

func writeByType(
	t *testing.T, handler http.Handler, route, mark, login string, at time.Time, narrowing map[string]any,
) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{mark: at.UTC().Format(time.RFC3339Nano)}
	for name, value := range narrowing {
		body[name] = value
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, route, body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("POST %s %#v: status=%d body=%s", route, body, response.Code, response.Body.String())
	}
	return response
}

func markedByType(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	return apitest.MarkedBy(t, writeByType(t, handler, inboxReadByTypeRoute, "read_through", login, at, narrowing))
}

func dismissedByType(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	return apitest.DismissedBy(t, writeByType(t, handler, inboxDismissByTypeRoute, "dismiss_through", login, at, narrowing))
}

func TestAWriteNarrowedByTypeTakesOnlyTheThreadsOfThoseTypes(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	replies := map[string]any{"type": []string{"comment", "message"}}
	unread := func() []string {
		t.Helper()
		return apitest.UnreadThreads(t, seed.Handler, "alice")
	}
	sorted := func(threads ...string) []string {
		slices.Sort(threads)
		return threads
	}

	if marked := markedByType(t, seed.Handler, "alice", time.Now(), replies); marked != 2 {
		t.Fatalf("Mark all read under Comment and Message marked %d threads, want the comment and the message thread", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.decision, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Comment and Message, unread = %v, want the three ask threads and the agent thread %v", got, want)
	}
	if marked := markedByType(t, seed.Handler, "alice", time.Now(), map[string]any{"type": []string{"decision"}}); marked != 1 {
		t.Fatalf("Mark all read under Decision marked %d threads, want the decision's", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Decision, unread = %v, want %v", got, want)
	}

	if dismissed := dismissedByType(t, seed.Handler, "alice", time.Now(), replies); dismissed != 2 {
		t.Fatalf("a dismissal under Comment and Message took %d threads, want the comment and the message thread", dismissed)
	}
	if got, want := apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateInboxForTest),
		sorted(seed.question, seed.approval, seed.decision, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Comment and Message, the Inbox holds %v, want the ask threads and the agent thread %v", got, want)
	}
	if got, want := apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateDismissedForTest),
		sorted(seed.comment, seed.message); !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Comment and Message, the Dismissed view holds %v, want %v", got, want)
	}

	restoreMessages := map[string]any{"type": []string{"message"}, "restore": true}
	if restored := dismissedByType(t, seed.Handler, "alice", time.Now(), restoreMessages); restored != 0 {
		t.Fatalf("a restore under Message put back %d threads, want none: no thread is a message's", restored)
	}
	if dismissed := dismissedByType(t, seed.Handler, "alice", time.Now(), map[string]any{"type": []string{"decision"}}); dismissed != 1 {
		t.Fatalf("a dismissal under Decision took %d threads, want the decision's", dismissed)
	}
	restore := map[string]any{"type": []string{"comment"}, "restore": true}
	if restored := dismissedByType(t, seed.Handler, "alice", time.Now(), restore); restored != 2 {
		t.Fatalf("a restore under Comment put back %d threads, want the comment and the message thread", restored)
	}
	if got, want := apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateDismissedForTest), []string{seed.decision}; !slices.Equal(got, want) {
		t.Fatalf("after the restore under Comment, the Dismissed view holds %v, want the decision's thread %v", got, want)
	}
}

func TestAWriteNarrowedByAnAskTypeTakesThatTypesThreadsAlone(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	sorted := func(threads ...string) []string {
		slices.Sort(threads)
		return threads
	}
	question := map[string]any{"type": []string{"question"}}
	approval := map[string]any{"type": []string{"approval"}}

	if marked := markedByType(t, seed.Handler, "alice", time.Now(), question); marked != 1 {
		t.Fatalf("Mark all read under Question marked %d threads, want the question's", marked)
	}
	if got, want := apitest.UnreadThreads(t, seed.Handler, "alice"),
		sorted(seed.approval, seed.decision, seed.comment, seed.message, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Question, unread = %v, want every thread but the question's %v", got, want)
	}
	if marked := markedByType(t, seed.Handler, "alice", time.Now(), approval); marked != 1 {
		t.Fatalf("Mark all read under Approval marked %d threads, want the approval's", marked)
	}
	if got, want := apitest.UnreadThreads(t, seed.Handler, "alice"),
		sorted(seed.decision, seed.comment, seed.message, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Approval, unread = %v, want %v", got, want)
	}

	if dismissed := dismissedByType(t, seed.Handler, "alice", time.Now(), approval); dismissed != 1 {
		t.Fatalf("a dismissal under Approval took %d threads, want the approval's", dismissed)
	}
	if got, want := apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateDismissedForTest), []string{seed.approval}; !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Approval, the Dismissed view holds %v, want the approval's thread %v", got, want)
	}
}

func TestAWriteByTypeRefusesWhatItCannotNarrow(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for route, mark := range map[string]string{
		inboxReadByTypeRoute:    "read_through",
		inboxDismissByTypeRoute: "dismiss_through",
	} {
		for name, refusal := range map[string]struct {
			body map[string]any
			code string
		}{
			"no mark":      {map[string]any{"type": []string{"comment"}}, "INVALID_STATE"},
			"no type":      {map[string]any{mark: now}, "INVALID_QUERY"},
			"empty list":   {map[string]any{mark: now, "type": []string{}}, "INVALID_QUERY"},
			"a kind":       {map[string]any{mark: now, "type": []string{"reply"}}, "INVALID_QUERY"},
			"empty type":   {map[string]any{mark: now, "type": []string{""}}, "INVALID_QUERY"},
			"unknown type": {map[string]any{mark: now, "type": []string{"comment", "ask"}}, "INVALID_QUERY"},
		} {
			t.Run(route+" "+name, func(t *testing.T) {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, route, refusal.body, "alice")
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
					t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), refusal.code)
				}
			})
		}
		bearer := apitest.SessionRequest(t, handler, http.MethodPost, route, map[string]any{mark: now, "type": []string{"comment"}})
		if bearer.Code != http.StatusForbidden {
			t.Fatalf("a session's POST %s: status=%d body=%s, want 403", route, bearer.Code, bearer.Body.String())
		}
	}
}

func patchMarksOfType(t *testing.T, handler http.Handler, query string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks"+query, body, "alice")
}

func TestAMarksWriteNarrowedByTypeTakesOnlyTheThreadsOfThoseTypes(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	all := []string{seed.question, seed.approval, seed.decision, seed.comment, seed.message, seed.agent}
	write := func(types string, set map[string]any, filter map[string]any) int {
		t.Helper()
		body := map[string]any{"set": set}
		if filter != nil {
			body["filter"] = filter
		}
		response := patchMarksOfType(t, seed.Handler, "?type="+types, body)
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH /api/v2/me/marks?type=%s %v: status=%d body=%s", types, body, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct{ Updated int }](t, response).Updated
	}
	require := func(after string, got []string, left ...string) {
		t.Helper()
		want := slices.DeleteFunc(slices.Clone(all), func(thread string) bool { return slices.Contains(left, thread) })
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: threads %v, want %v", after, got, want)
		}
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	if updated := write("message", map[string]any{"read_through": now()}, nil); updated != 0 {
		t.Fatalf("type=message marked %d threads read, want none: no thread is a message's", updated)
	}
	if updated := write("comment", map[string]any{"read_through": now()}, nil); updated != 2 {
		t.Fatalf("type=comment marked %d threads read, want the comment and the message thread", updated)
	}
	require("unread after type=comment is read", apitest.UnreadThreads(t, seed.Handler, "alice"), seed.comment, seed.message)
	if updated := write("decision,agent", map[string]any{"read_through": now()}, map[string]any{"project": []string{"none"}}); updated != 1 {
		t.Fatalf("type=decision,agent under project none marked %d threads read, want the agent thread", updated)
	}
	require("unread after the filter's project beside type", apitest.UnreadThreads(t, seed.Handler, "alice"), seed.comment, seed.message, seed.agent)

	if updated := write("comment,message", map[string]any{"dismissed_through": now()}, nil); updated != 2 {
		t.Fatalf("type=comment,message dismissed %d threads, want the comment and the message thread", updated)
	}
	require("the Inbox after the dismissal", apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateInboxForTest), seed.comment, seed.message)

	if updated := write("message", map[string]any{"dismissed": false}, nil); updated != 0 {
		t.Fatalf("type=message restored %d threads, want none: no thread is a message's", updated)
	}
	if updated := write("decision", map[string]any{"dismissed_through": now()}, nil); updated != 1 {
		t.Fatalf("type=decision dismissed %d threads, want the decision's", updated)
	}
	if updated := write("comment", map[string]any{"dismissed": false}, nil); updated != 2 {
		t.Fatalf("type=comment restored %d threads, want the comment and the message thread", updated)
	}
	require("the Inbox after the restore", apitest.ThreadsInState(t, seed.Handler, "alice", inbox.MyRepliesStateInboxForTest), seed.decision)
}

func TestAMarksWriteRefusesATypeItCannotNarrowBy(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	set := map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
	unread := apitest.UnreadThreads(t, seed.Handler, "alice")
	for name, refused := range map[string]struct {
		query string
		body  map[string]any
		code  string
	}{
		"beside items": {"?type=comment", map[string]any{"items": []map[string]any{
			{"kind": "thread", "id": seed.comment, "read_through": set["read_through"]},
		}}, "INVALID_INPUT"},
		"beside filter.kind": {"?type=comment", map[string]any{"filter": map[string]any{"kind": []string{"reply"}}, "set": set}, "INVALID_INPUT"},
		"without a set":      {"?type=comment", map[string]any{"filter": map[string]any{}}, "INVALID_INPUT"},
		"empty list":         {"?type=", map[string]any{"set": set}, "INVALID_QUERY"},
		"empty member":       {"?type=comment,", map[string]any{"set": set}, "INVALID_QUERY"},
		"unknown value":      {"?type=comment,ask", map[string]any{"set": set}, "INVALID_QUERY"},
		"a kind":             {"?type=reply", map[string]any{"set": set}, "INVALID_QUERY"},
	} {
		response := patchMarksOfType(t, seed.Handler, refused.query, refused.body)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; response.Code != http.StatusBadRequest || code != refused.code {
			t.Errorf("type %s: status=%d body=%s, want 400 %s", name, response.Code, response.Body.String(), refused.code)
		}
		if got := apitest.UnreadThreads(t, seed.Handler, "alice"); !slices.Equal(got, unread) {
			t.Errorf("type %s was refused, and unread = %v, want %v as before", name, got, unread)
		}
	}
}
