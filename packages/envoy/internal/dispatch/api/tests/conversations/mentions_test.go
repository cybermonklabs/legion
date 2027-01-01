//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	mentionAlice = "alice@example.com"
	mentionGhost = "never-signed-in@example.com"

	aliceLink = "[@Alice](dispatch://person/alice@example.com)"
	ghostLink = "[@Ghost](dispatch://person/never-signed-in@example.com)"
)

type mentionFixture struct {
	handler  http.Handler
	database *store.Store
	issue    string
}

func newMentionFixture(t *testing.T) mentionFixture {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, mentionAlice, apitest.MentionBob, apitest.MentionCarol)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention recipients", "An issue to discuss.")
	return mentionFixture{handler: handler, database: database, issue: issue.Key}
}

func (f mentionFixture) issuePath(collection string) string {
	return "/api/v2/issues/" + f.issue + "/" + collection
}

func (f mentionFixture) Request(t *testing.T, login, method, path string, input any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, f.handler, method, path, input, login)
	if response.Code != status {
		t.Fatalf("%s %s as %s: status = %d, want %d; body = %s", method, path, login, response.Code, status, response.Body.String())
	}
	return response
}

func (f mentionFixture) Comment(t *testing.T, login string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.Request(t, login, http.MethodPost, f.issuePath("comments"), input, http.StatusCreated)
}

func (f mentionFixture) Ask(t *testing.T, question string) *httptest.ResponseRecorder {
	t.Helper()
	return f.Request(t, mentionAlice, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", map[string]any{
		"question": question, "asked_of": apitest.MentionBob,
	}, http.StatusCreated)
}

func (f mentionFixture) Answer(t *testing.T, id, answer string) *httptest.ResponseRecorder {
	t.Helper()
	return f.Request(t, apitest.MentionBob, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
		"text": answer, "expected_edited_at": nil,
	}, http.StatusOK)
}

func (f mentionFixture) threadRowCount(t *testing.T, login, thread string, want int) {
	t.Helper()
	var got int
	err := f.database.Pool.QueryRow(t.Context(), `
		select count(*) from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&got)
	if err != nil {
		t.Fatalf("count %s's stored rows for %s: %v", login, thread, err)
	}
	if got != want {
		t.Errorf("%s has %d stored rows for thread %s, want %d", login, got, thread, want)
	}
}

func (f mentionFixture) requireIssueWrites(t *testing.T, wantComments, wantThreads int) {
	t.Helper()
	var comments, threads int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from user_threads where issue_key = $1)
	`, f.issue).Scan(&comments, &threads); err != nil {
		t.Fatalf("read persisted comments and thread rows: %v", err)
	}
	if comments != wantComments || threads != wantThreads {
		t.Errorf("the issue has %d comments and %d thread rows, want %d and %d", comments, threads, wantComments, wantThreads)
	}
}

func (f mentionFixture) v2Threads(t *testing.T, login, state string) []displaymodel.MyReplyRow {
	t.Helper()
	response := f.Request(t, login, http.MethodGet, "/api/v2/me/threads?state="+state, nil, http.StatusOK)
	return apitest.DecodeBody[struct {
		Items []displaymodel.MyReplyRow `json:"items"`
	}](t, response).Items
}

func (f mentionFixture) inbox(t *testing.T, login, state string) inbox.Page {
	t.Helper()
	actor := model.BrowserActor(login)
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		t.Fatalf("bind %s's browser credential: %v", login, err)
	}
	page, err := inbox.Read(t.Context(), f.database.Pool, inbox.Request{
		Reader: login, Who: actor, Credential: credential, State: state,
		WaitingOn: inbox.WaitingOnMe, RewriteBound: core.AskRewriteBoundForTest(),
	})
	if err != nil {
		t.Fatalf("inbox.Read for %s, state=%s: %v", login, state, err)
	}
	return page
}

func mentionInboxThread(t *testing.T, page inbox.Page, thread string) displaymodel.MyReplyRow {
	t.Helper()
	if len(page.Threads) != 1 || page.Threads[0].ThreadID != thread {
		t.Fatalf("inbox.Read threads = %+v, want only %s", page.Threads, thread)
	}
	stored := page.Threads[0]
	row, answered, err := apiMoveInbox.ScanMyReplyRowForTest(t.Context(), stored.Row, apitest.TestOrigins)
	if err != nil {
		t.Fatalf("read inbox.Read's row for %s: %v", thread, err)
	}
	if answered != stored.Answer.Held() {
		t.Fatalf("inbox.Read for %s: answer flag = %v, answer record held = %v", thread, answered, stored.Answer.Held())
	}
	if answered {
		ask, err := apiMoveInbox.ScanMyReplyAnswerForTest(stored.Answer)
		if err != nil {
			t.Fatalf("read inbox.Read's answer for %s: %v", thread, err)
		}
		apiMoveInbox.AnswerReplyForTest(&row.Reply, ask, apitest.TestOrigins)
	}
	return row
}

func requireMentionNewest(t *testing.T, surface string, row displaymodel.MyReplyRow, thread, kind, line, author string, at time.Time, unreadCount int) {
	t.Helper()
	if row.ThreadID != thread || row.Unread != (unreadCount > 0) || row.UnreadCount != unreadCount {
		t.Errorf("%s: thread=%s unread=%v unread_count=%d, want %s/%v/%d", surface,
			row.ThreadID, row.Unread, row.UnreadCount, thread, unreadCount > 0, unreadCount)
	}
	if row.Reply.FirstLine != line || row.Reply.Author.Kind != "user" || row.Reply.Author.ID != author ||
		row.Reply.Kind != kind || !row.Reply.CreatedAt.Equal(at) {
		t.Errorf("%s: newest write = %+v, want kind=%s text=%q author=%s at %s", surface, row.Reply, kind, line, author, at)
	}
}

func TestAMentionedNonparticipantGetsAnUnreadRow(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{"body": "The rollout started."}))
	prior := apitest.DecodeBody[model.Comment](t, f.Comment(t, apitest.MentionCarol, map[string]any{
		"body": "The first checks passed.", "reply_to": root.ID,
	}))
	f.threadRowCount(t, apitest.MentionBob, root.ID, 0)
	if page := f.inbox(t, apitest.MentionBob, inbox.StateUnread); len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Fatalf("before the mention, Bob has %d thread rows and %d unread, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}

	body := "Can " + apitest.BobLink + " check the rollout?"
	response := f.Comment(t, mentionAlice, map[string]any{"body": body, "reply_to": root.ID})
	written := apitest.DecodeBody[model.Comment](t, response)
	apitest.RequireMentionPeople(t, response, apitest.MentionBob)
	page := f.inbox(t, apitest.MentionBob, inbox.StateUnread)
	if page.Counts.ThreadsUnread != 1 {
		t.Errorf("Bob's Inbox unread thread count = %d, want 1", page.Counts.ThreadsUnread)
	}
	row := mentionInboxThread(t, page, root.ID)
	requireMentionNewest(t, "inbox.Read", row, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if row.Kind != "comment" || row.Reply.ID != written.ID || row.ReadThrough == nil ||
		!row.ReadThrough.Equal(written.CreatedAt.Add(-time.Microsecond)) || row.ReadThrough.Before(prior.CreatedAt) {
		t.Errorf("Inbox row = %+v, want comment %s, read through the older reply but not the mention", row, written.ID)
	}

	listed := apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=unread")
	drawn := apitest.ReplyRow(t, listed, root.ID)
	requireMentionNewest(t, "v1 unread", drawn, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if drawn.Version == nil {
		t.Fatal("v1 unread row has no dismissal version")
	}
	dismiss := func(version int64, want int) {
		t.Helper()
		id := "reply:" + root.ID
		response := f.Request(t, apitest.MentionBob, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{
			"threads": []string{id}, "seen_replies": map[string]any{id: map[string]int64{"version": version}},
		}, http.StatusOK)
		if got := apitest.DismissedBy(t, response); got != want {
			t.Fatalf("dismiss at version %d changed %d rows, want %d", version, got, want)
		}
	}

	const laterBody = "The rollout is now complete."
	later := apitest.DecodeBody[model.Comment](t, f.Comment(t, apitest.MentionCarol, map[string]any{
		"body": laterBody, "reply_to": root.ID,
	}))
	dismiss(*drawn.Version, 0)
	fresh := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=unread"), root.ID)
	requireMentionNewest(t, "v1 after the later reply", fresh, root.ID, "reply", laterBody, apitest.MentionCarol, later.CreatedAt, 2)
	if fresh.Version == nil || *fresh.Version != *drawn.Version+1 {
		t.Fatalf("the later reply did not advance the drawn version once: old=%+v new=%+v", drawn, fresh)
	}
	dismiss(*fresh.Version, 1)
	if got := apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=inbox").Rows; len(got) != 0 {
		t.Errorf("v1 inbox after dismissal = %+v, want no rows", got)
	}
	dismissed := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=dismissed"), root.ID)
	if dismissed.DismissedAt == nil {
		t.Error("v1 dismissed row has no dismissal mark")
	}
	if got := apitest.RestoreRows(t, f.handler, apitest.MentionBob, "reply:"+root.ID); got != 1 {
		t.Fatalf("restore changed %d rows, want 1", got)
	}
	if response := apitest.MarkThreadRead(t, f.handler, apitest.MentionBob, root.ID, fresh.Reply.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("mark read: status = %d, body = %s", response.Code, response.Body.String())
	}
	page = f.inbox(t, apitest.MentionBob, inbox.StateUnread)
	if len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Errorf("after marking read, Bob has %d unread thread rows and count %d, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}
	read := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=inbox"), root.ID)
	requireMentionNewest(t, "v1 inbox after mark read", read, root.ID, "reply", laterBody, apitest.MentionCarol, later.CreatedAt, 0)
}

func TestAMentionOfAParticipantChangesNothingMore(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := apitest.DecodeBody[model.Comment](t, f.Comment(t, apitest.MentionBob, map[string]any{"body": "The job started."}))
	f.Comment(t, mentionAlice, map[string]any{"body": "It is running.", "reply_to": root.ID})
	before := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=unread"), root.ID)
	if before.Version == nil || before.ReadThrough == nil || before.UnreadCount != 1 {
		t.Fatalf("Bob's existing row before mention = %+v, want a versioned row with one unread reply", before)
	}

	body := "Thanks, " + apitest.BobLink + "."
	written := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{"body": body, "reply_to": root.ID}))
	after := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=unread"), root.ID)
	if after.Version == nil || *after.Version != *before.Version+1 || after.ReadThrough == nil || !after.ReadThrough.Equal(*before.ReadThrough) {
		t.Errorf("Bob's mention changed more than an ordinary reply: before=%+v after=%+v", before, after)
	}
	requireMentionNewest(t, "v1 participant row", after, root.ID, "reply", body, mentionAlice, written.CreatedAt, 2)
	f.threadRowCount(t, apitest.MentionBob, root.ID, 1)
}

type namedInThread struct {
	thread, newest string
	at             time.Time
	replies        string
	inThread       map[string]any
}

func (f mentionFixture) nameInThread(t *testing.T, path, thread, body string, inThread map[string]any) namedInThread {
	t.Helper()
	input := maps.Clone(inThread)
	input["body"] = body
	written := apitest.DecodeBody[model.Comment](t, f.Request(t, mentionAlice, http.MethodPost, path, input, http.StatusCreated))
	return namedInThread{thread, "reply", written.CreatedAt, path, inThread}
}

func (f mentionFixture) threadPart(t *testing.T, login, thread string) string {
	t.Helper()
	var part string
	if err := f.database.Pool.QueryRow(t.Context(), `
		select row(kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id, unread, dismissed_at, version)::text
		from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&part); err != nil {
		t.Fatalf("read %s's row of thread %s: %v", login, thread, err)
	}
	return part
}

func TestAMentionGivesASnoozeAloneAPart(t *testing.T) {
	t.Parallel()
	const dave = "dave@example.com"
	const named = "For " + apitest.BobLink + " and " + apitest.CarolLink + "."
	ask := func(t *testing.T, f mentionFixture, login, question, askedOf string) model.Ask {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, f.Request(t, login, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks",
			map[string]any{"question": question, "asked_of": askedOf}, http.StatusCreated))
	}
	for name, write := range map[string]func(t *testing.T, f mentionFixture, snooze func(kind, thread string)) namedInThread{
		"a comment": func(t *testing.T, f mentionFixture, _ func(string, string)) namedInThread {
			written := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{"body": named}))
			return namedInThread{written.ID, "reply", written.CreatedAt, f.issuePath("comments"), map[string]any{"reply_to": written.ID}}
		},
		"a question": func(t *testing.T, f mentionFixture, _ func(string, string)) namedInThread {
			asked := ask(t, f, mentionAlice, named, dave)
			return namedInThread{asked.ID, "reply", asked.CreatedAt, f.issuePath("comments"), map[string]any{"ask_id": asked.ID}}
		},
		"an issue message": func(t *testing.T, f mentionFixture, _ func(string, string)) namedInThread {
			written := apitest.CreateIssueMessage(t, f.handler, f.issue, map[string]any{"body": named}, mentionAlice)
			return namedInThread{written.ID, "reply", written.CreatedAt, f.issuePath("messages"), map[string]any{"in_reply_to": written.ID}}
		},
		"a reply on an issue": func(t *testing.T, f mentionFixture, snooze func(string, string)) namedInThread {
			root := apitest.DecodeBody[model.Comment](t, f.Comment(t, dave, map[string]any{"body": "The rollout started."})).ID
			snooze("comment", root)
			return f.nameInThread(t, f.issuePath("comments"), root, named, map[string]any{"reply_to": root})
		},
		"a reply on a document": func(t *testing.T, f mentionFixture, snooze func(string, string)) namedInThread {
			path := "/api/v2/artifacts/" + testserver.CreateProjectDocument(t, f.handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n").ID + "/comments"
			root := apitest.DecodeBody[model.Comment](t, f.Request(t, dave, http.MethodPost, path, map[string]any{"body": "Is it current?"}, http.StatusCreated)).ID
			snooze("comment", root)
			return f.nameInThread(t, path, root, named, map[string]any{"reply_to": root})
		},
		"a reply to an open question": func(t *testing.T, f mentionFixture, snooze func(string, string)) namedInThread {
			asked := ask(t, f, mentionAlice, "Is the build green?", dave).ID
			snooze("ask", asked)
			return f.nameInThread(t, f.issuePath("comments"), asked, named, map[string]any{"ask_id": asked})
		},
		"an answer": func(t *testing.T, f mentionFixture, snooze func(string, string)) namedInThread {
			asked := ask(t, f, dave, "Who deploys it?", mentionAlice).ID
			snooze("ask", asked)
			answered := apitest.DecodeBody[model.Ask](t, f.Request(t, mentionAlice, http.MethodPost, "/api/v1/asks/"+asked+"/answer",
				map[string]any{"text": named, "expected_edited_at": nil}, http.StatusOK))
			return namedInThread{asked, "answer", answered.Answer.At, f.issuePath("comments"), map[string]any{"ask_id": asked}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMentionFixture(t)
			apitest.SeedPeople(t, f.database, dave)
			storetest.LetThreadRowsLackAPart(t, f.database)
			written := write(t, f, func(kind, thread string) {
				storetest.PlantSnoozeAlone(t, f.database, apitest.MentionBob, kind, thread)
			})
			requireBothUnread := func(kind, line, author string, at time.Time, count int) {
				t.Helper()
				if bob, carol := f.threadPart(t, apitest.MentionBob, written.thread), f.threadPart(t, apitest.MentionCarol, written.thread); bob != carol {
					t.Errorf("after %q Bob's row is %s, want Carol's, %s", line, bob, carol)
				}
				for _, login := range []string{apitest.MentionBob, apitest.MentionCarol} {
					requireMentionNewest(t, login, mentionInboxThread(t, f.inbox(t, login, inbox.StateUnread), written.thread),
						written.thread, kind, line, author, at, count)
				}
			}
			requireBothUnread(written.newest, named, mentionAlice, written.at, 1)

			const later = "It is done."
			input := maps.Clone(written.inThread)
			input["body"] = later
			replied := apitest.DecodeBody[struct {
				CreatedAt time.Time `json:"created_at"`
			}](t, f.Request(t, dave, http.MethodPost, written.replies, input, http.StatusCreated))
			requireBothUnread("reply", later, dave, replied.CreatedAt, 2)
		})
	}
}

func TestAMentionKeepsASnoozeThatCommitsBesideIt(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	storetest.LetThreadRowsLackAPart(t, f.database)
	root := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{"body": "The rollout started."})).ID
	snooze := lockstep.HoldRow(t, f.database, &lockstep.Hold{Name: "Bob's snooze"}, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key) values ($1, $2, 'comment', 'TEST', $3)
		on conflict (login, thread_id) do update set read_through = null`, apitest.MentionBob, root, f.issue)
	body := "Can " + apitest.BobLink + " check it?"
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		replied <- apitest.DispatchRequest(t, f.handler, http.MethodPost, f.issuePath("comments"), map[string]any{"body": body, "reply_to": root}, mentionAlice)
	}()
	storetest.WaitForLockWaiters(t, snooze.Tx, 1)
	if err := snooze.Tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit Bob's snooze: %v", err)
	}
	written := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "the reply that names Bob", <-replied, http.StatusCreated))
	requireMentionNewest(t, "the thread that Bob snoozed beside the mention", mentionInboxThread(t, f.inbox(t, apitest.MentionBob, inbox.StateUnread), root),
		root, "reply", body, mentionAlice, written.CreatedAt, 1)
}

func TestAMentionInAQuestionThatWaitsOnThePersonChangesNoInbox(t *testing.T) {
	t.Parallel()
	read := func(planted bool) map[string]string {
		f := newMentionFixture(t)
		storetest.LetThreadRowsLackAPart(t, f.database)
		ask := apitest.DecodeBody[model.Ask](t, f.Ask(t, "Is the rollout ready?")).ID
		f.Request(t, apitest.MentionBob, http.MethodPatch, "/api/v2/me/marks/ask/"+ask, map[string]any{"snoozed_until": "2126-01-07T00:00:00Z"}, http.StatusOK)
		if planted {
			storetest.PlantSnoozeAlone(t, f.database, apitest.MentionBob, "ask", ask)
		}
		f.Comment(t, mentionAlice, map[string]any{"body": "Can " + apitest.BobLink + " say?", "ask_id": ask})
		answers := map[string]string{}
		for _, path := range []string{"/api/v2/me/inbox", "/api/v1/me/replies?state=unread", "/api/v1/me/replies?state=inbox", "/api/v2/me/marks"} {
			answers[path] = apitest.AlikeOnEachRig(f.Request(t, apitest.MentionBob, http.MethodGet, path, nil, http.StatusOK).Body.String())
		}
		return answers
	}
	without := read(false)
	for path, got := range read(true) {
		if got != without[path] {
			t.Errorf("where Bob held a snooze alone, GET %s answers %s\nwant %s", path, got, without[path])
		}
	}
}

func TestAMentionDoesNotReachTheWriter(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.Comment(t, mentionAlice, map[string]any{"body": "Note to " + aliceLink + "."})
	written := apitest.DecodeBody[model.Comment](t, response)
	apitest.RequireMentionPeople(t, response)
	f.threadRowCount(t, mentionAlice, written.ID, 1)
	mark, unread := apitest.ThreadMark(t, f.database, mentionAlice, written.ID)
	if unread || !mark.Equal(written.CreatedAt) {
		t.Errorf("the ordinary writer row has read_through=%s unread=%v, want %s and false", mark, unread, written.CreatedAt)
	}
}

func TestAMentionNamedTwiceIsOneRow(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	storetest.LetThreadRowsLackAPart(t, f.database)
	snoozed := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{"body": "The build started."})).ID
	storetest.PlantSnoozeAlone(t, f.database, apitest.MentionBob, "comment", snoozed)
	twice := apitest.BobLink + " can ask " + apitest.BobLink + " about the build."
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"two body links", map[string]any{"body": twice}},
		{"explicit target and body link", map[string]any{"body": "For " + apitest.BobLink, "mentions": []map[string]string{{"target": "person:" + apitest.MentionBob}}}},
		{"two body links in a thread that Bob only snoozed", map[string]any{"body": twice, "reply_to": snoozed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := f.Comment(t, mentionAlice, tc.body)
			written := apitest.DecodeBody[model.Comment](t, response)
			thread := written.ID
			if written.ReplyTo != nil {
				thread = *written.ReplyTo
			}
			apitest.RequireMentionPeople(t, response, apitest.MentionBob)
			f.threadRowCount(t, apitest.MentionBob, thread, 1)
			row := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionBob, "?state=unread"), thread)
			if row.Reply.ID != written.ID || row.UnreadCount != 1 {
				t.Errorf("Bob's row = %+v, want the one write %s unread", row, written.ID)
			}
		})
	}
}

func TestACitationReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.Comment(t, mentionAlice, map[string]any{
		"body": "See [Bob](dispatch://person/bob@example.com) in the authors list.",
	})
	apitest.RequireMentionPeople(t, response)
	f.threadRowCount(t, apitest.MentionBob, apitest.DecodeBody[model.Comment](t, response).ID, 0)

	t.Run("image alt does not deliver but a nearby picker link does", func(t *testing.T) {
		response := f.Comment(t, mentionAlice, map[string]any{
			"body": "![caption " + apitest.BobLink + "](image.png) Ask " + apitest.CarolLink + ".",
		})
		written := apitest.DecodeBody[model.Comment](t, response)
		apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
		f.threadRowCount(t, apitest.MentionBob, written.ID, 0)
		f.threadRowCount(t, apitest.MentionCarol, written.ID, 1)
	})

	t.Run("reference image alt does not deliver but a nearby picker link does", func(t *testing.T) {
		body := "![" + apitest.BobLink + "][logo] Ask " + apitest.CarolLink + ".\n\n[logo]: /logo.png"
		display := pmdoc.ReadForDisplay(body, pmdoc.DisplayBody)
		if len(display.Children) == 0 || len(display.Children[0].Children) == 0 || display.Children[0].Children[0].Type != "image" {
			t.Fatal("the comment display must draw the reference image")
		}
		response := f.Comment(t, mentionAlice, map[string]any{"body": body})
		written := apitest.DecodeBody[model.Comment](t, response)
		apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
		f.threadRowCount(t, apitest.MentionBob, written.ID, 0)
		f.threadRowCount(t, apitest.MentionCarol, written.ID, 1)
	})
}

func TestAReferenceImageOnlySuppressesMentionsWhenDrawnAsAnImage(t *testing.T) {
	t.Parallel()
	image := "![" + apitest.BobLink + "][logo]"
	const definition = "[logo]: /logo.png"
	for _, row := range []struct {
		name, body string
		deliver    bool
	}{
		{"image drawn", image + "\n\n" + definition, false},
		{"definition in front matter", "---\n" + definition + "\n---\n" + image, true},
		{"quote after unclosed front matter", "---\n> " + definition + "\n\n" + image, true},
		{"leading zero cannot interrupt paragraph", "x\n01. " + definition + "\n\n" + image, true},
		{"image after front matter", "---\nheading: T\n---\n" + image + "\n\n" + definition, false},
		{"case-folded image after byte order mark and CRLF", "\uFEFFIntro\r\n\r\n" + image + "\r\n\r\n[LOGO]: /logo.png", false},
		{"image without a definition", image, true},
		{"definition only in a code block", image + "\n\n```\n" + definition + "\n```", true},
		{"reference link rather than image", "[" + apitest.BobLink + "][logo]\n\n" + definition, true},
		{"definition outside the fallback block", image + "\n\n" + definition + "\n\n| a |\n| - |\n| b | c |", true},
		{"footnote definition", "![" + apitest.BobLink + "][^n]\n\n[^n]: note", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			shown := false
			pmdoc.Walk(pmdoc.ReadForDisplay(row.body, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
				for _, mark := range node.Marks {
					if attrs, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && attrs.Href.Value() == "dispatch://person/"+apitest.MentionBob {
						shown = true
					}
				}
				return true
			})
			if shown != row.deliver {
				t.Fatalf("display drew Bob's link: %v, want %v", shown, row.deliver)
			}
			want := []string(nil)
			if row.deliver {
				want = []string{apitest.MentionBob}
			}
			if got := threads.PeopleIn(row.body, apitest.TestOrigins); !slices.Equal(got, want) {
				t.Errorf("mention recipients = %q, want %q", got, want)
			}
			refs := pmdoc.ReadBodyReferences(row.body, apitest.TestOrigins)
			wantRef := text.Located{
				Ref:           text.Ref{Kind: "person", ID: apitest.MentionBob},
				Offset:        strings.Index(row.body, "dispatch://person/"+apitest.MentionBob),
				Address:       true,
				PersonMention: row.deliver,
			}
			if len(refs) != 1 || refs[0] != wantRef {
				t.Errorf("body references = %+v, want %+v", refs, wantRef)
			}
		})
	}
}

func TestAMentionInCodeReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	for _, tc := range []struct{ name, body string }{
		{"inline", "Type `" + apitest.BobLink + "` to show the link source."},
		{"fenced", "An example link:\n\n```markdown\n" + apitest.BobLink + "\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := f.Comment(t, mentionAlice, map[string]any{"body": tc.body})
			apitest.RequireMentionPeople(t, response)
			f.threadRowCount(t, apitest.MentionBob, apitest.DecodeBody[model.Comment](t, response).ID, 0)
		})
	}
}

func TestAMentionDoesNotReachAPersonWhoCannotReadTheProject(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	apitest.SeedExec(t, f.database, "make TEST private", `update projects set visibility = 'private', owner = $1 where key = 'TEST'`, mentionAlice)
	apitest.SeedExec(t, f.database, "list Carol on TEST", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('TEST', 'person', $1, '{"kind":"user","id":"alice@example.com"}')
	`, apitest.MentionCarol)
	for _, tc := range []struct {
		login string
		sees  bool
	}{{apitest.MentionBob, false}, {apitest.MentionCarol, true}} {
		viewer, err := access.Resolve(t.Context(), f.database.Pool, model.BrowserActor(tc.login))
		if err != nil {
			t.Fatalf("resolve %s: %v", tc.login, err)
		}
		if got := slices.Contains(viewer.Sees, "TEST"); got != tc.sees {
			t.Fatalf("fixture: %s sees TEST = %v, want %v (viewer %+v)", tc.login, got, tc.sees, viewer)
		}
	}

	response := f.Comment(t, mentionAlice, map[string]any{"body": "For " + apitest.BobLink + " and " + apitest.CarolLink + "."})
	written := apitest.DecodeBody[model.Comment](t, response)
	apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
	f.threadRowCount(t, apitest.MentionBob, written.ID, 0)
	f.threadRowCount(t, apitest.MentionCarol, written.ID, 1)
	if page := f.inbox(t, apitest.MentionBob, inbox.StateUnread); len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Errorf("Bob's private-project Inbox read returned %d threads with %d unread, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}
}

func TestAnExplicitUnknownPersonIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("enrollment failure rolls back the comment", func(t *testing.T) {
		f := newMentionFixture(t)
		apitest.SeedExec(t, f.database, "refuse Bob's thread inserts", `
			alter table user_threads add constraint mention_test_refusal check (login <> 'bob@example.com')
		`)
		input := map[string]any{"body": "Please review, " + apitest.BobLink + "."}
		f.Request(t, mentionAlice, http.MethodPost, f.issuePath("comments"), input, http.StatusInternalServerError)
		f.requireIssueWrites(t, 0, 0)

		apitest.SeedExec(t, f.database, "allow Bob's thread inserts", `alter table user_threads drop constraint mention_test_refusal`)
		accepted := f.Comment(t, mentionAlice, input)
		apitest.RequireMentionPeople(t, accepted, apitest.MentionBob)
		f.requireIssueWrites(t, 1, 2)
	})
	f := newMentionFixture(t)
	response := f.Request(t, mentionAlice, http.MethodPost, f.issuePath("comments"), map[string]any{
		"body": "For " + apitest.BobLink + ".", "mentions": []map[string]string{{"target": "person:" + mentionGhost}},
	}, http.StatusBadRequest)
	if got := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code; got != "MENTION_INPUT" {
		t.Errorf("unknown explicit person: code = %q, want MENTION_INPUT; body = %s", got, response.Body.String())
	}
	f.requireIssueWrites(t, 0, 0)

	accepted := f.Comment(t, mentionAlice, map[string]any{
		"body": "The logs are ready.", "mentions": []map[string]string{{"target": "person:" + apitest.MentionBob}},
	})
	apitest.RequireMentionPeople(t, accepted, apitest.MentionBob)
	f.threadRowCount(t, apitest.MentionBob, apitest.DecodeBody[model.Comment](t, accepted).ID, 1)
}

func TestABodyMentionOfAnUnknownLoginReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.Comment(t, mentionAlice, map[string]any{"body": "For " + ghostLink + "."})
	apitest.RequireMentionPeople(t, response)
	f.threadRowCount(t, mentionGhost, apitest.DecodeBody[model.Comment](t, response).ID, 0)
}

func TestAMentionInAnAnswerReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	ask := apitest.DecodeBody[model.Ask](t, f.Ask(t, "Where are the logs?"))
	f.threadRowCount(t, apitest.MentionCarol, ask.ID, 0)

	body := "The logs are ready for " + apitest.CarolLink + "."
	response := f.Answer(t, ask.ID, body)
	answered := apitest.DecodeBody[model.Ask](t, response)
	apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}
	row := mentionInboxThread(t, f.inbox(t, apitest.MentionCarol, inbox.StateUnread), ask.ID)
	requireMentionNewest(t, "inbox.Read after mention in answer", row, ask.ID, "answer", body, apitest.MentionBob, answered.Answer.At, 1)
}

func TestAMentionInAnIssueMessageReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := apitest.CreateIssueMessage(t, f.handler, f.issue, map[string]any{"body": "Is the build green?"}, mentionAlice)
	parent := apitest.CreateIssueMessage(t, f.handler, f.issue, map[string]any{
		"body": "Yes, the build is green.", "in_reply_to": root.ID,
	}, apitest.MentionBob)
	if parent.InReplyTo == nil || *parent.InReplyTo != root.ID {
		t.Fatalf("message reply parent = %v, want the root %s", parent.InReplyTo, root.ID)
	}
	f.threadRowCount(t, apitest.MentionCarol, root.ID, 0)
	body := "Can " + apitest.CarolLink + " deploy it?"
	response := f.Request(t, mentionAlice, http.MethodPost, f.issuePath("messages"), map[string]any{
		"body": body, "in_reply_to": parent.ID,
	}, http.StatusCreated)
	written := apitest.DecodeBody[model.Message](t, response)
	apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
	if written.InReplyTo == nil || *written.InReplyTo != parent.ID {
		t.Fatalf("mention message parent = %v, want the intermediate reply %s", written.InReplyTo, parent.ID)
	}
	row := mentionInboxThread(t, f.inbox(t, apitest.MentionCarol, inbox.StateUnread), root.ID)
	requireMentionNewest(t, "inbox.Read for the message root", row, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if row.Kind != "message" || row.Reply.ID != written.ID || row.ReadThrough == nil || row.ReadThrough.Before(parent.CreatedAt) {
		t.Errorf("message thread = %+v, want the root's thread with only the newest reply unread", row)
	}
	f.threadRowCount(t, apitest.MentionCarol, parent.ID, 0)
	f.threadRowCount(t, apitest.MentionCarol, written.ID, 0)
}

func TestAMentionInAnAskQuestionReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	question := "Can " + apitest.CarolLink + " review the rollout plan?"
	response := f.Ask(t, question)
	ask := apitest.DecodeBody[model.Ask](t, response)
	apitest.RequireMentionPeople(t, response, apitest.MentionCarol)
	check := func(line, author, kind string, at time.Time, count int) {
		t.Helper()
		v1 := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, apitest.MentionCarol, "?state=unread"), ask.ID)
		requireMentionNewest(t, "v1 unread", v1, ask.ID, kind, line, author, at, count)
		v2 := f.v2Threads(t, apitest.MentionCarol, "unread")
		if len(v2) != 1 {
			t.Fatalf("v2 unread returned %d rows, want 1: %+v", len(v2), v2)
		}
		requireMentionNewest(t, "v2 unread", v2[0], ask.ID, kind, line, author, at, count)
		page := f.inbox(t, apitest.MentionCarol, inbox.StateUnread)
		if len(page.Asks) != 0 || page.Counts.AsksWaiting != 0 || page.Counts.ThreadsUnread != 1 {
			t.Errorf("Carol's Inbox has %d asks and counts %+v, want just the unread thread (the ask waits on Bob)", len(page.Asks), page.Counts)
		}
		row := mentionInboxThread(t, page, ask.ID)
		requireMentionNewest(t, "inbox.Read", row, ask.ID, kind, line, author, at, count)
	}
	check(question, mentionAlice, "reply", ask.CreatedAt, 1)

	const answer = "Yes; the plan is ready to review."
	answered := apitest.DecodeBody[model.Ask](t, f.Answer(t, ask.ID, answer))
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}
	check(answer, apitest.MentionBob, "answer", answered.Answer.At, 2)

	if response := apitest.MarkThreadRead(t, f.handler, apitest.MentionCarol, ask.ID, ask.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("mark just the question read: status = %d, body = %s", response.Code, response.Body.String())
	}
	check(answer, apitest.MentionBob, "answer", answered.Answer.At, 1)
}

func TestTheQuestionCountsOnlyBeforeItWasRead(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	ask := apitest.DecodeBody[model.Ask](t, f.Ask(t, "Is the rollout ready?"))
	const reply = "All checks passed."
	replied := apitest.DecodeBody[model.Comment](t, f.Comment(t, apitest.MentionCarol, map[string]any{"body": reply, "ask_id": ask.ID}))
	asker := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, mentionAlice, "?state=unread"), ask.ID)
	requireMentionNewest(t, "asker after the reply", asker, ask.ID, "reply", reply, apitest.MentionCarol, replied.CreatedAt, 1)
	const answer = "Yes, start the rollout."
	answered := apitest.DecodeBody[model.Ask](t, f.Answer(t, ask.ID, answer))
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}

	for _, tc := range []struct {
		login string
		count int
		mark  time.Time
	}{{mentionAlice, 2, ask.CreatedAt}, {apitest.MentionCarol, 1, replied.CreatedAt}} {
		v1 := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.handler, tc.login, "?state=unread"), ask.ID)
		direct := mentionInboxThread(t, f.inbox(t, tc.login, inbox.StateUnread), ask.ID)
		for _, row := range []displaymodel.MyReplyRow{v1, direct} {
			requireMentionNewest(t, tc.login, row, ask.ID, "answer", answer, apitest.MentionBob, answered.Answer.At, tc.count)
			if row.ReadThrough == nil || !row.ReadThrough.Equal(tc.mark) {
				t.Errorf("%s's read mark = %v, want %s", tc.login, row.ReadThrough, tc.mark)
			}
		}
	}
}

func TestAMentionInV2WritesReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	issue := "/api/v2/issues/" + f.issue
	commentResponse := f.Request(t, mentionAlice, http.MethodPost, issue+"/comments",
		map[string]any{"body": "For " + apitest.CarolLink}, http.StatusCreated)
	apitest.RequireMentionPeople(t, commentResponse, apitest.MentionCarol)
	comment := apitest.DecodeBody[model.Comment](t, commentResponse)
	f.threadRowCount(t, apitest.MentionCarol, comment.ID, 1)

	messageResponse := f.Request(t, mentionAlice, http.MethodPost, issue+"/messages",
		map[string]any{"body": "For " + apitest.CarolLink}, http.StatusCreated)
	apitest.RequireMentionPeople(t, messageResponse, apitest.MentionCarol)
	message := apitest.DecodeBody[model.Message](t, messageResponse)
	f.threadRowCount(t, apitest.MentionCarol, message.ID, 1)

	askResponse := f.Request(t, mentionAlice, http.MethodPost, issue+"/asks",
		map[string]any{"question": "Can " + apitest.CarolLink + " check the rollout?", "asked_of": apitest.MentionBob}, http.StatusCreated)
	apitest.RequireMentionPeople(t, askResponse, apitest.MentionCarol)
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	f.threadRowCount(t, apitest.MentionCarol, ask.ID, 1)

	answerResponse := f.Request(t, apitest.MentionBob, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "answered", "text": "The logs are ready for " + apitest.CarolLink, "expected_edited_at": nil}, http.StatusOK)
	apitest.RequireMentionPeople(t, answerResponse, apitest.MentionCarol)
	f.threadRowCount(t, apitest.MentionCarol, ask.ID, 1)
}

func TestARevokedPersonCannotReadTheirMentionedThread(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedPeople(t, database, mentionAlice, apitest.MentionBob, apitest.MentionCarol)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Private mention", "A rollout to discuss.")
	f := mentionFixture{handler: handler, database: database, issue: issue.Key}
	by := model.Actor{Kind: "user", ID: mentionAlice}
	apitest.AccessWrite(t, database, "make the project private and name two readers", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "TEST", mentionAlice, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "TEST", "private", by); err != nil {
			return err
		}
		for _, login := range []string{apitest.MentionBob, apitest.MentionCarol} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, login, by); err != nil {
				return err
			}
		}
		return nil
	})
	response := f.Comment(t, mentionAlice, map[string]any{"body": "Private rollout for " + apitest.BobLink + " and " + apitest.CarolLink})
	apitest.RequireMentionPeople(t, response, apitest.MentionBob, apitest.MentionCarol)
	comment := apitest.DecodeBody[model.Comment](t, response)
	check := func(login string, want int) {
		t.Helper()
		v1 := apitest.GetMyReplies(t, handler, login, "?state=unread&limit=1")
		v2 := f.v2Threads(t, login, "unread")
		page := f.inbox(t, login, inbox.StateUnread)
		wire := apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, f.Request(t, login, http.MethodGet, "/api/v2/me/inbox?state=unread", nil, http.StatusOK))
		counts := apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, f.Request(t, login, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, http.StatusOK))
		for _, view := range []struct {
			name string
			size int
		}{
			{"v1 rows", len(v1.Rows)}, {"v1 total", v1.Total}, {"v2 rows", len(v2)},
			{"Inbox rows", len(page.Threads)}, {"Inbox count", page.Counts.ThreadsUnread},
			{"v2 Inbox rows", len(wire.Items)}, {"v2 Inbox count", wire.Counts.ThreadsUnread},
			{"v2 counts-only unread", counts.Counts.ThreadsUnread},
		} {
			if view.size != want {
				t.Errorf("%s: %s = %d, want %d", login, view.name, view.size, want)
			}
		}
		if want == 1 {
			apitest.ReplyRow(t, v1, comment.ID)
			mentionInboxThread(t, page, comment.ID)
			if len(v2) == 1 && v2[0].ThreadID != comment.ID {
				t.Errorf("v2 returned %s, want %s", v2[0].ThreadID, comment.ID)
			}
			if len(wire.Items) == 1 && (wire.Items[0].Thread == nil || wire.Items[0].Thread.ThreadID != comment.ID) {
				t.Errorf("v2 Inbox returned %+v, want thread %s", wire.Items[0], comment.ID)
			}
		}
	}
	retired := apitest.DecodeBody[model.Comment](t, f.Comment(t, mentionAlice, map[string]any{
		"body": "Handled by " + apitest.BobLink + " and " + apitest.CarolLink,
	}))
	positions := make(map[string]string, 2)
	for _, login := range []string{apitest.MentionBob, apitest.MentionCarol} {
		if got := testserver.DismissRows(t, handler, database, login, "reply:"+retired.ID); got != 1 {
			t.Fatalf("%s dismissed %d threads, want the new mention", login, got)
		}
		row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, login, "?state=dismissed"), retired.ID)
		if row.DismissedAt == nil {
			t.Fatalf("%s's dismissed thread has no position", login)
		}
		positions[login] = "/api/v2/me/threads?state=dismissed&after=" +
			url.QueryEscape(row.DismissedAt.Format(time.RFC3339Nano)+","+retired.ID)
		f.Request(t, login, http.MethodGet, positions[login], nil, http.StatusOK)
	}
	document := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	f.Request(t, apitest.MentionBob, http.MethodGet, document, nil, http.StatusOK)
	check(apitest.MentionBob, 1)
	apitest.AccessWrite(t, database, "remove Bob from the access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, apitest.MentionBob, by)
		return err
	})
	f.threadRowCount(t, apitest.MentionBob, comment.ID, 1)
	f.Request(t, apitest.MentionBob, http.MethodGet, document, nil, http.StatusNotFound)
	f.Request(t, apitest.MentionCarol, http.MethodGet, document, nil, http.StatusOK)
	check(apitest.MentionBob, 0)
	check(apitest.MentionCarol, 1)
	f.Request(t, apitest.MentionBob, http.MethodGet, positions[apitest.MentionBob], nil, http.StatusBadRequest)
	f.Request(t, apitest.MentionCarol, http.MethodGet, positions[apitest.MentionCarol], nil, http.StatusOK)
}

func TestASessionCanMentionItsPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "session-that-mentions-its-person"
	credential := apitest.LiveNamedToken(caller.Jkt)
	credential.Person = mentionAlice
	rig.Broker.Says(token, credential)
	apitest.SeedPeople(t, rig.Database, mentionAlice)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.BrokerTestProject, "title": "Owner mention", "spec": "A rollout to discuss."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", token,
		map[string]any{"body": "Ready for " + aliceLink}))
	if response.Code != http.StatusCreated {
		t.Fatalf("session comment returned %d: %s", response.Code, response.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, response)
	if comment.Author.Kind != "session" || comment.Author.Owner == nil || *comment.Author.Owner != mentionAlice {
		t.Fatalf("writer = %+v, want the session with a distinct person owner", comment.Author)
	}
	apitest.RequireMentionPeople(t, response, mentionAlice)
	apitest.ReplyRow(t, apitest.GetMyReplies(t, rig.Handler, mentionAlice, "?state=unread"), comment.ID)
}

func TestAPickerCanMentionAPersonWithAnApostropheInTheirLogin(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	const login = "o'connor@example.com"
	const body = "Ready for [@O'Connor](dispatch://person/o'connor@example.com)."
	apitest.SeedPeople(t, f.database, login)
	response := f.Comment(t, mentionAlice, map[string]any{"body": body})
	apitest.RequireMentionPeople(t, response, login)
	comment := apitest.DecodeBody[model.Comment](t, response)
	page := f.inbox(t, login, inbox.StateUnread)
	row := mentionInboxThread(t, page, comment.ID)
	requireMentionNewest(t, "Inbox", row, comment.ID, "reply", body, mentionAlice, comment.CreatedAt, 1)
}
