//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/resttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func baseStoreThenReleaseOne(t *testing.T, base func(*store.Store)) *store.Store {
	t.Helper()
	database := apitest.OpenMovedPostsBase(t)
	base(database)
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the base's writes through release one's migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
	return database
}

func appendBaseEvent(t *testing.T, database *store.Store, issue, project, kind string, payload any) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the %s payload: %v", kind, err)
	}
	var issueKey, projectKey any
	if issue != "" {
		issueKey = issue
	} else {
		projectKey = project
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with appended as (
			insert into events (issue_key, project_key, seq, type, actor, payload, notify)
			values ($1, $2, coalesce((select last_seq from issues where key = $1) + 1, (select last_seq from projects where key = $2) + 1),
			        $3, '{"kind":"user","id":"alice"}', $4::jsonb, false)
			returning seq, created_at
		), issue as (
			update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		)
		update projects set last_seq = appended.seq from appended where projects.key = $2
	`, issueKey, projectKey, kind, encoded); err != nil {
		t.Fatalf("append the base's %s: %v", kind, err)
	}
}

const (
	movedIssueRoot   = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a01"
	movedIssueReply  = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a02"
	movedDirectRoot  = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a03"
	movedDirectReply = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a04"
)

// A message alice sent to session s-planner on the release before this one, which s-planner
// answered, is one conversation of s-planner's: GET /api/v2/agents/s-planner/comments lists it once
// and unread, alice's Inbox lists it once as an Agent row holding the unread reply, and her Agents
// badge counts that one reply. The three reads take the same roots, so the badge and the list agree
// with the conversation.
func TestTheAgentInboxCountsWhatTheConversationShows(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	resttest.ExecAll(t, database, "write the base's message to a session, its attempt and the session's answer",
		[]any{`insert into messages (id, author, body, target, created_at)
		       values ($1, '{"kind":"user","id":"alice"}', 'A question for the planner.', 'session:s-planner', now() - interval '2 minutes')`, movedDirectRoot},
		[]any{`insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		       values ($1, 1, 'btw', 's-planner', 'sent')`, movedDirectRoot},
		[]any{`insert into messages (id, author, body, in_reply_to, target, created_at)
		       values ($1, '{"kind":"session","id":"s-planner"}', 'The planner answers.', $2, 'session:s-planner', now() - interval '1 minute')`,
			movedDirectReply, movedDirectRoot},
	)
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return response
	}
	conversations := 0
	for _, row := range apitest.DecodeBody[core.PageForTest[struct {
		ID     string `json:"id"`
		Unread bool   `json:"unread"`
	}]](t, read("/api/v2/agents/s-planner/comments")).Items {
		if row.ID == movedDirectRoot && row.Unread {
			conversations++
		}
	}
	inbox := 0
	for _, row := range apitest.DecodeBody[displaymodel.MyRepliesResponse](t, read("/api/v1/me/replies?kind=agent&state=unread")).Rows {
		if row.ThreadID == movedDirectRoot && row.Reply.ID == movedDirectReply {
			inbox++
		}
	}
	badge := apitest.DecodeBody[apiinbox.UserAgentStatesForTest](t, read("/api/v1/me/agents/state"))["s-planner"].UnreadReplies
	if conversations != 1 || inbox != 1 || badge != 1 {
		t.Fatalf("s-planner's conversation is listed unread %d times, alice's Inbox lists it %d times and her badge counts %d unread replies; want each 1",
			conversations, inbox, badge)
	}
}

// A message thread the release before this one wrote is the thread of the comment with its
// root's id, and alice's Inbox row of it, which that release keyed as kind message
// (user_threads.kind), reads as a comment thread: the list draws it as kind comment at the
// comment's address, a Mark all read narrowed to type comment marks it, and one narrowed to type
// message, which names no row, leaves it unread. Production change that fails it: the Inbox
// reading the row's stored kind (myRepliesPageRows, inboxReplyMatchQuery) rather than message as
// comment.
func TestTheInboxReadTypeMessageReadsAsComment(t *testing.T) {
	t.Parallel()
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		resttest.ExecAll(t, database, "write the base's message thread",
			[]any{`insert into projects (key, name, default_assignee) values ('INBX', 'An Inbox', 'alice')`},
			[]any{`insert into issues (key, project_key, number, title, created_by, rank)
			       values ('INBX-1', 'INBX', 1, 'A message thread', '{"kind":"user","id":"alice"}', 'U0001')`},
			[]any{`insert into messages (id, issue_key, author, body, created_at)
			       values ($1, 'INBX-1', '{"kind":"user","id":"alice"}', 'The thread''s root.', now() - interval '2 minutes')`, movedIssueRoot},
			[]any{`insert into messages (id, issue_key, author, body, in_reply_to, created_at)
			       values ($1, 'INBX-1', '{"kind":"user","id":"bob"}', 'Bob''s reply.', $2, now() - interval '1 minute')`, movedIssueReply, movedIssueRoot},
		)
	})
	var kind string
	if err := database.Pool.QueryRow(context.Background(),
		`select kind from user_threads where login = 'alice' and thread_id = $1`, movedIssueRoot).Scan(&kind); err != nil || kind != "message" {
		t.Fatalf("alice's Inbox row of the base's thread is kind %q (%v), want message, as the release before stored it", kind, err)
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	unread := func() *displaymodel.MyReplyRow {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?state=unread", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("alice's unread Inbox rows: status=%d body=%s", response.Code, response.Body.String())
		}
		rows := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, response).Rows
		if index := slices.IndexFunc(rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == movedIssueRoot }); index >= 0 {
			return &rows[index]
		}
		return nil
	}
	row := unread()
	if row == nil {
		t.Fatal("alice's unread Inbox rows do not list the base's thread")
	}
	if row.Kind != "comment" || row.Ref != "/issues/INBX-1/comments/"+movedIssueRoot || row.Reply.ID != movedIssueReply {
		t.Fatalf("the base's thread is drawn as kind %q at %q with reply %q, want kind comment at /issues/INBX-1/comments/%s with reply %s",
			row.Kind, row.Ref, row.Reply.ID, movedIssueRoot, movedIssueReply)
	}
	for _, mark := range []struct {
		typ    string
		marked int
	}{{"message", 0}, {"comment", 1}} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read-by-type", map[string]any{
			"type": []string{mark.typ}, "read_through": time.Now().UTC().Format(time.RFC3339Nano),
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("Mark all read under type %s: status=%d body=%s", mark.typ, response.Code, response.Body.String())
		}
		if marked := apitest.DecodeBody[apiinbox.InboxReadResponseForTest](t, response).Marked; marked != mark.marked {
			t.Fatalf("Mark all read under type %s marked %d threads, want %d", mark.typ, marked, mark.marked)
		}
	}
	if row := unread(); row != nil {
		t.Fatalf("after Mark all read under type comment the base's thread is still unread: %+v", *row)
	}
}

// The mark of kind message on a direct conversation, GET /api/v2/me/marks/message/{id}, reads the
// conversation's dismissal on the comment side (user_agent_comment_thread_dismissed): a
// conversation the release before this one wrote and alice dismissed there, which the copy
// carried, and one this release began and alice dismissed, which has no message side, each read
// as dismissed, by id and in the list of her message marks. Production change that fails it: the
// marks of kind message read from user_agent_thread_dismissed (messageMarksQuery), which holds no
// row of the second.
func TestTheMarkKindMessageReadsAsComment(t *testing.T) {
	t.Parallel()
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		resttest.ExecAll(t, database, "write the base's direct conversation and alice's dismissal of it",
			[]any{`insert into messages (id, author, body, target, created_at)
			       values ($1, '{"kind":"user","id":"alice"}', 'A one-off question.', 'session:s1', now() - interval '2 minutes')`, movedDirectRoot},
			[]any{`insert into messages (id, author, body, in_reply_to, target, created_at)
			       values ($1, '{"kind":"session","id":"s1"}', 'An answer.', $2, 'session:s1', now() - interval '1 minute')`, movedDirectReply, movedDirectRoot},
			[]any{`insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', $1, now())`, movedDirectRoot},
		)
	})
	var begun string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, created_at)
		values ('s1', '{"kind":"user","id":"alice"}', 'A question this release sent.', now() - interval '1 minute')
		returning id::text`).Scan(&begun); err != nil {
		t.Fatalf("write this release's direct post: %v", err)
	}
	resttest.ExecAll(t, database, "answer and dismiss this release's conversation",
		[]any{`insert into comments (direct_session_id, reply_to, author, body)
		       values ('s1', $1, '{"kind":"session","id":"s1"}', 'Its answer.')`, begun},
		[]any{`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'alice', now())`, begun},
	)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	listed := map[string]bool{}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind=message", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("alice's message marks: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, mark := range apitest.DecodeBody[core.PageForTest[apiinbox.MarkV2ForTest]](t, response).Items {
		listed[mark.ID] = mark.Dismissed != nil && *mark.Dismissed
	}
	for _, conversation := range []struct{ what, root string }{
		{"the conversation the base wrote and alice dismissed there", movedDirectRoot},
		{"the conversation this release began and alice dismissed", begun},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/message/"+conversation.root, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", conversation.what, response.Code, response.Body.String())
		}
		mark := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, response)
		if mark.Dismissed == nil || !*mark.Dismissed || mark.DismissedAt == nil {
			t.Errorf("%s: its mark reads %s, want dismissed with its time", conversation.what, response.Body.String())
		}
		if !listed[conversation.root] {
			t.Errorf("%s: alice's message marks %v do not list it dismissed", conversation.what, listed)
		}
	}
}

// GET /api/v1/issues/{key}/comments?order=activity&person=none answers the agents' threads: each
// thread in which no person wrote and that is on no text, a message that an agent wrote to another
// among them. person=in answers the threads a person wrote in, and each thread whose root was a
// message that an agent wrote to nobody, also once an edit mentions an agent in it. Neither answers
// a thread whose root the issue project's daemon wrote on no text, also once a person replied in it,
// so each other thread is on one of the two pages. Production change that fails it: the route
// refusing person=none (parseThreadPage taking "in" alone), which answers 400 INVALID_QUERY, or
// commentThreadsWith reading no mention of a moved root, or one that an edit added.
func TestTheCommentThreadsListTakesPersonNone(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const key = "AGNT-1"
	resttest.ExecAll(t, database, "write the issue and its threads",
		[]any{`insert into projects (key, name, default_assignee) values ('AGNT', 'The agents', 'alice')`},
		[]any{`insert into issues (key, project_key, number, title, created_by, rank)
		       values ('AGNT-1', 'AGNT', 1, 'Agents talk', '{"kind":"user","id":"alice"}', 'U0001')`},
	)
	thread := func(rootAuthor, replyAuthor model.Actor) string {
		t.Helper()
		encode := func(actor model.Actor) string {
			encoded, err := json.Marshal(actor)
			if err != nil {
				t.Fatalf("encode %+v: %v", actor, err)
			}
			return string(encoded)
		}
		var root string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'A thread''s root.') returning id::text`,
			key, encode(rootAuthor)).Scan(&root); err != nil {
			t.Fatalf("write a root by %+v: %v", rootAuthor, err)
		}
		resttest.ExecAll(t, database, "write a reply", []any{`insert into comments (issue_key, reply_to, author, body)
			values ($1, $2, $3::jsonb, 'A reply.')`, key, root, encode(replyAuthor)})
		return root
	}
	session := func(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }
	agents := thread(session("s-alpha"), session("s-beta"))
	people := thread(session("s-alpha"), model.Actor{Kind: "user", ID: "alice"})
	daemon := thread(session(core.LegionDaemonSessionOfForTest(key)), session("s-alpha"))
	answeredDaemon := thread(session(core.LegionDaemonSessionOfForTest(key)), model.Actor{Kind: "user", ID: "alice"})
	resttest.ExecAll(t, database, "write the base's thread of agents' messages",
		[]any{`insert into messages (id, issue_key, author, body, created_at)
		       values ($1, $2, '{"kind":"session","id":"s-alpha"}', 'The base''s root.', now() - interval '2 minutes')`, movedIssueRoot, key},
		[]any{`insert into messages (id, issue_key, author, body, in_reply_to, created_at)
		       values ($1, $2, '{"kind":"session","id":"s-beta"}', 'The base''s reply.', $3, now() - interval '1 minute')`, movedIssueReply, key, movedIssueRoot},
	)
	const (
		addressed  = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a05"
		editedNote = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a06"
		daemonNote = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a07"
	)
	resttest.ExecAll(t, database, "write the base's message to an agent, a note that an edit mentions an agent in, and the daemon's",
		[]any{`insert into messages (id, issue_key, author, body, target) values
		       ($1, $4, '{"kind":"session","id":"s-alpha"}', 'To an agent.', 'role:reviewer'),
		       ($2, $4, '{"kind":"session","id":"s-alpha"}', 'To nobody.', null),
		       ($3, $4, jsonb_build_object('kind', 'session', 'id', $5::text), 'Planning started.', null)`,
			addressed, editedNote, daemonNote, key, core.LegionDaemonSessionOfForTest(key)},
		[]any{`insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		       values ($1, 1, 'btw', '', 'sent')`, addressed},
		[]any{`insert into comment_mentions (comment_id, target, delivery, added_at)
		       values ($1, 'role:reviewer', 'steer', now())`, editedNote},
	)
	listed := func(person string) []string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments?order=activity&person="+person, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the threads under person=%s: status=%d body=%s", person, response.Code, response.Body.String())
		}
		ids := []string{}
		for _, row := range apitest.DecodeBody[struct {
			Threads []struct {
				Comment struct {
					ID string `json:"id"`
				} `json:"comment"`
			} `json:"threads"`
		}](t, response).Threads {
			ids = append(ids, row.Comment.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for _, page := range []struct {
		person string
		want   []string
	}{
		{"none", []string{agents, addressed}},
		{"in", []string{people, movedIssueRoot, editedNote}},
	} {
		slices.Sort(page.want)
		if got := listed(page.person); !slices.Equal(got, page.want) {
			t.Errorf("person=%s lists %v, want %v (the agents' thread %s, the base's note %s, its edited note %s and its message to an agent %s, the person's %s, the daemon's %s, its message %s, and %s, which a person answered)",
				page.person, got, page.want, agents, movedIssueRoot, editedNote, addressed, people, daemon, daemonNote, answeredDaemon)
		}
	}
}

// An agent's message to nobody, by the message route of either version, the reason it gives for an
// issue's state, and its comment whose request says note, by the comment route of either version and
// also under the issue's own address, are comments that it wrote for the issue's people: each reads
// note true, and person=in lists its thread. Its comment to nobody without note and its message to
// another agent, with its reply there, read no note, and person=none lists them. A person's message
// reads no note. Production change that fails it: postIssueMessage or PrepareStateReason storing no
// note, WriteComment dropping the request's note or storing one for a post of another kind, or
// commentThreadsWith reading comments.moved alone.
func TestAnAgentsPostForTheIssuesPeopleStandsWithTheirThreads(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PROJ", "An agent's posts", "A spec")
	post := func(target string, input map[string]any) string {
		t.Helper()
		input["actor"] = apitest.SessionActor()
		return testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, target, input))
	}
	v1, v2 := "/api/v1/issues/"+issue.Key, "/api/v2/issues/"+issue.Key
	post(v1+"/messages", map[string]any{"body": "The plan is written."})
	post(v2+"/messages", map[string]any{"body": "The tests pass."})
	apitest.RequireTaken(t, "the agent's state write", apitest.SessionRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "in_progress", "reason": "The review asked for a test.", "actor": apitest.SessionActor()}), http.StatusOK)
	post(v2+"/comments", map[string]any{"body": "A comment to nobody."})
	for _, noted := range []struct {
		target string
		input  map[string]any
	}{
		{v1 + "/comments", map[string]any{"body": "The release is out.", "note": true}},
		{v2 + "/comments", map[string]any{"body": "The branch is closed.", "note": true}},
		{v2 + "/comments", map[string]any{"body": "The freeze is over.", "note": true, "under": "dispatch://" + issue.Key}},
	} {
		noted.input["actor"] = apitest.SessionActor()
		response := apitest.SessionRequest(t, handler, http.MethodPost, noted.target, noted.input)
		apitest.RequireTaken(t, "the agent's note", response, http.StatusCreated)
		if !apitest.DecodeBody[struct {
			Note bool `json:"note"`
		}](t, response).Note {
			t.Errorf("the answer to %q reads no note: %s", noted.input["body"], response.Body.String())
		}
	}
	addressed := post(v2+"/messages", map[string]any{"body": "To another agent.", "target": "role:reviewer", "delivery": "aside"})
	post(v2+"/messages", map[string]any{"body": "And one thing more.", "in_reply_to": addressed})
	testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, v1+"/messages", map[string]any{"body": "A person's message."}, "alice"))

	for person, want := range map[string]map[string]bool{
		"in": {"The plan is written.": true, "The tests pass.": true, "The review asked for a test.": true, "A person's message.": false,
			"The release is out.": true, "The branch is closed.": true, "The freeze is over.": true},
		"none": {"A comment to nobody.": false, "To another agent.": false},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, v1+"/comments?order=activity&person="+person, nil, "alice")
		apitest.RequireTaken(t, "the threads under person="+person, response, http.StatusOK)
		got := map[string]bool{}
		for _, thread := range apitest.DecodeBody[struct {
			Threads []struct {
				Comment struct {
					Body string `json:"body"`
					Note bool   `json:"note"`
				} `json:"comment"`
				Replies []struct {
					Note bool `json:"note"`
				} `json:"replies"`
			} `json:"threads"`
		}](t, response).Threads {
			got[thread.Comment.Body] = thread.Comment.Note
			for _, reply := range thread.Replies {
				if reply.Note {
					t.Errorf("a reply under %q reads note true", thread.Comment.Body)
				}
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("person=%s lists these threads with their note: %v, want %v", person, got, want)
		}
	}
}

// A request's note is refused with the reason where the comment is not an agent's first comment of a
// thread on an issue that names nobody, and nothing is stored: a dropped note would leave the writer
// to believe that the issue's people see the comment. Production change that fails it:
// commentNoteRefusal losing a case, or ValidateAndWriteComment asking it before the links of the
// text are read.
func TestANoteOnACommentThatIsNoAgentsNoteIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PROJ", "A note refused", "A spec")
	testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Bob signs in."}, "bob@example.com"))
	document := testserver.CreateProjectDocument(t, handler, "PROJ", "Notes", "# Notes\n\nA note.\n")
	onIssue, onDocument := "/api/v2/issues/"+issue.Key+"/comments", "/api/v2/artifacts/"+document.ID+"/comments"
	root := testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, onIssue, map[string]any{"body": "A root.", "actor": apitest.SessionActor()}))
	ask := testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": "Which one?", "actor": apitest.SessionActor()}))
	stored := func() (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments`).Scan(&count); err != nil {
			t.Fatalf("count the comments: %v", err)
		}
		return count
	}
	before := stored()
	const reply, person, agent = "a reply stands in the thread", "one that names a person stands under All", "goes to the agents that it names"
	for _, refused := range []struct {
		name, target string
		input        map[string]any
		why          string
	}{
		{"a comment on a project document", onDocument, map[string]any{}, "on no issue"},
		{"a reply by reply_to", onIssue, map[string]any{"reply_to": root}, reply},
		{"a reply by ask_id", onIssue, map[string]any{"ask_id": ask}, reply},
		{"a reply by under", onIssue, map[string]any{"under": "dispatch://" + issue.Key + "/comment/" + root}, reply},
		{"a comment on a document's text", onIssue, map[string]any{"anchor": map[string]any{"artifact": "spec", "quote": "A spec"}}, "one on a document's text stands under All"},
		{"a person in mentions", onIssue, map[string]any{"mentions": []map[string]any{{"target": "person:bob@example.com"}}}, person},
		{"a person by a link", onIssue, map[string]any{"body": "See [@Bob](dispatch://person/bob@example.com)."}, person},
		{"an agent in mentions", onIssue, map[string]any{"mentions": []map[string]any{{"target": "role:reviewer"}}}, agent},
		{"an agent by a link", onIssue, map[string]any{"body": "See [the reviewer](dispatch://role/reviewer)."}, agent},
	} {
		input := map[string]any{"body": "For everyone.", "note": true, "actor": apitest.SessionActor()}
		maps.Copy(input, refused.input)
		t.Run(refused.name, func(t *testing.T) {
			response := apitest.SessionRequest(t, handler, http.MethodPost, refused.target, input)
			apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_COMMENT", refused.why, "send it without note")
		})
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, onIssue, map[string]any{"body": "For everyone.", "note": true}, "alice")
	apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_COMMENT", "a person's comment stands under All", "send it without note")
	if after := stored(); after != before {
		t.Errorf("the refused comments stored %d rows, want none", after-before)
	}
}

// A moved post's reference, dispatch://<key>/message/<id>, and its web address,
// <origin>/issues/<key>/messages/<id>, each written before release 1, open the comment with its
// id: the reference reads answer that comment's node and its words, and the post read at a cut
// before release 1's migrations answers it as the message stood then. Production change that
// fails it: the reference reads resolving kind message to the message tables, which release 1 does
// not read, or the post read at a cut reading the moved post's comment from its comment.* events
// alone, of which it has none.
func TestAMovedPostsReferenceAndWebAddressOpenItsComment(t *testing.T) {
	t.Parallel()
	const key, words = "REFS-1", "The moved post's words."
	var cutBefore string
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		resttest.ExecAll(t, database, "write the base's project, issue and message",
			[]any{`insert into projects (key, name, default_assignee) values ('REFS', 'References', 'alice')`},
			[]any{`insert into issues (key, project_key, number, title, created_by, rank)
			       values ('REFS-1', 'REFS', 1, 'A cited message', '{"kind":"user","id":"alice"}', 'U0001')`},
		)
		appendBaseEvent(t, database, "", "REFS", "project.created",
			map[string]any{"key": "REFS", "name": "References", "open_asks": 0, "gated_steps": []string{}})
		var issue model.Issue
		if err := database.Pool.QueryRow(context.Background(), `
			select key, project_key, number, title, status, rank, created_at, updated_at from issues where key = $1`, key,
		).Scan(&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Rank, &issue.CreatedAt, &issue.UpdatedAt); err != nil {
			t.Fatalf("read the base's issue: %v", err)
		}
		alice := model.Actor{Kind: "user", ID: "alice"}
		issue.CreatedBy, issue.Labels, issue.BlockedBy, issue.Advances = &alice, []string{}, []string{}, []model.IssueAdvance{}
		issue.Components = model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
		issue.ExternalLinks = []model.ExternalLink{}
		appendBaseEvent(t, database, key, "", "issue.created", model.NewIssueEventPayload(issue, model.ReferenceChanges{}))
		message := model.Message{ID: movedIssueRoot, IssueKey: new(key), Author: alice, Body: words, Deliveries: []model.MessageDelivery{}}
		if err := database.Pool.QueryRow(context.Background(), `
			insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)
			returning created_at`, movedIssueRoot, key, words).Scan(&message.CreatedAt); err != nil {
			t.Fatalf("write the base's message: %v", err)
		}
		appendBaseEvent(t, database, key, "", "message.created", model.MessageEventPayload{Message: message})
		cut := apitest.DatabaseCut(t, database)
		apitest.AwaitDatabasePast(t, database, cut.Time())
		cutBefore = cut.String()
	})
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	for _, reference := range []string{
		"dispatch://" + key + "/message/" + movedIssueRoot,
		apitest.TestServerURL + "/issues/" + key + "/messages/" + movedIssueRoot,
	} {
		t.Run(reference, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+url.Values{"to": {reference}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the reference read: status=%d body=%s", response.Code, response.Body.String())
			}
			if node := apitest.DecodeBody[struct{ Node model.GraphNode }](t, response).Node; node.Kind != "comment" || node.ID != movedIssueRoot {
				t.Errorf("the reference read answers node %s %s, want the comment %s", node.Kind, node.ID, movedIssueRoot)
			}
			response = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/reference-targets?"+url.Values{"ref": {reference}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the reference targets read: status=%d body=%s", response.Code, response.Body.String())
			}
			targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
			if len(targets) != 1 || targets[0].Gone || !strings.Contains(targets[0].Name, "The moved post") {
				t.Errorf("the reference targets read answers %s, want the comment's words", response.Body.String())
			}
		})
	}
	for _, read := range []string{"/api/v1/comments/" + movedIssueRoot, "/api/v1/issues/" + key + "/messages/" + movedIssueRoot} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOfValue(t, read, cutBefore), nil, "alice")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), words) || !strings.Contains(response.Body.String(), movedIssueRoot) {
			t.Errorf("%s at a cut before the migration: status=%d body=%s, want the post as it stood", read, response.Code, response.Body.String())
		}
	}
}
