//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func readList[Answer any](t *testing.T, rig seenRig, path string) Answer {
	t.Helper()
	return apitest.DecodeBody[Answer](t, apitest.WantStatus(t, "GET "+path, rig.send(t, http.MethodGet, path, nil), http.StatusOK))
}

func (rig seenRig) replyAgain(t *testing.T, project, root string) string {
	t.Helper()
	apitest.WantStatus(t, "another reply of "+seenSessions[project], apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true", map[string]any{
		"actor": map[string]any{"kind": "session", "id": seenSessions[project]}, "attempt": 1, "body": "It still burns.",
	}), http.StatusCreated)
	var reply string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from comments where reply_to = $1 order by created_at desc limit 1`, root).Scan(&reply); err != nil {
		t.Fatalf("read the newest reply of %s: %v", root, err)
	}
	return reply
}

func (rig seenRig) conversationsListed(t *testing.T) (listed map[string][]string, unread int) {
	t.Helper()
	session := seenSessions[countsPublicProject]
	listed = map[string][]string{}
	say := func(root string, words ...any) {
		listed[root] = append(listed[root], strings.TrimSpace(fmt.Sprintln(words...)))
	}
	row := func(list string, row displaymodel.MyReplyRow) {
		if row.Unread != (row.UnreadCount > 0) || row.UnreadCount != len(row.UnreadReplyIDs) {
			t.Errorf("%s holds a conversation that is unread %t, with %d unread replies: %q", list, row.Unread, row.UnreadCount, row.UnreadReplyIDs)
		}
		say(row.ThreadID, append([]any{list}, strings.Join(row.UnreadReplyIDs, " "))...)
	}
	for _, state := range []string{"unread", "inbox", "dismissed"} {
		for _, thread := range readList[apitest.MyThreadsV2](t, rig, "/api/v2/me/threads?kind=reply,agent&state="+state).Items {
			row("threads "+state, thread)
		}
	}
	for _, state := range []string{"unread", "inbox"} {
		answer := readList[apiinbox.MeInboxForTest](t, rig, "/api/v2/me/inbox?state="+state)
		for _, entry := range answer.Items {
			row("inbox "+state, *entry.Thread)
		}
		if state == "unread" && answer.Counts.ThreadsUnread != len(answer.Items) {
			t.Errorf("the Inbox counts %d unread threads and lists %d", answer.Counts.ThreadsUnread, len(answer.Items))
		}
	}
	for _, root := range readList[struct {
		Items []struct {
			ID     string `json:"id"`
			Unread bool   `json:"unread"`
		} `json:"items"`
	}](t, rig, "/api/v2/agents/"+session+"/comments").Items {
		say(root.ID, "the agent's conversations, unread", root.Unread)
	}
	for _, mark := range readList[struct {
		Items []apiinbox.MarkV2ForTest `json:"items"`
	}](t, rig, "/api/v2/me/marks?kind=message").Items {
		say(mark.ID, "marks, dismissed", *mark.Dismissed)
	}
	unread = readList[apiinbox.UserAgentStatesForTest](t, rig, "/api/v1/me/agents/state")[session].UnreadReplies
	if mark := readList[apiinbox.MarkV2ForTest](t, rig, "/api/v2/me/marks/agent/"+session); *mark.UnreadReplies != unread {
		t.Errorf("the mark of the agent counts %d unread replies, and the state of the agents %d", *mark.UnreadReplies, unread)
	}
	return listed, unread
}

// TestEachListAgreesOnWhatIsUnread: a reply is read by the time up to which the person read its agent, by the one up to which
// they read its conversation, or by its id, and each list that names a conversation says the same of it. A reply in
// passed_unread_replies is read by the time of its agent, and not by that of its conversation.
func TestEachListAgreesOnWhatIsUnread(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	const project = countsPublicProject
	session := seenSessions[project]
	exec := func(what, statement string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, rig.database, what, statement, append([]any{seenReader}, args...)...)
	}
	begin := func() (root, reply string) {
		t.Helper()
		root = rig.direct(t, project)
		return root, rig.replyTo(t, root)
	}
	lines := func(unread bool, replies ...string) []string {
		ids := ""
		if len(replies) > 0 {
			ids = " " + strings.Join(replies, " ")
		}
		said := []string{"threads inbox" + ids, "inbox inbox" + ids, fmt.Sprint("the agent's conversations, unread ", unread)}
		if unread {
			said = append([]string{"threads unread" + ids, "inbox unread" + ids}, said...)
		}
		slices.Sort(said)
		return said
	}
	want := map[string][]string{}

	readPast := func(reply string) {
		t.Helper()
		exec("read a conversation past a reply", `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, passed_unread_replies)
			select $1, later.reply_to, 'comment', $2, max(later.created_at), array[$3::uuid] from comments later
			where later.reply_to = (select reply_to from comments where id = $3) group by later.reply_to`, session, reply)
	}

	byAgent, cleared := begin()
	readPast(cleared)
	exec("read the agent", `insert into user_agents (login, session_id, read_through) values ($1, $2, now())`, session)
	want[byAgent] = lines(false)

	byNothing, unread := begin()
	want[byNothing] = lines(true, unread)

	byConversation, _ := begin()
	readOn, _ := begin()
	later := rig.replyAgain(t, project, readOn)
	exec("read two conversations", `insert into user_threads (login, thread_id, kind, agent_session_id, read_through)
		select $1, reply.reply_to, 'comment', $2, min(reply.created_at) from comments reply where reply.reply_to = any($3::uuid[]) group by reply.reply_to`,
		session, []string{byConversation, readOn})
	passedBy, passed := begin()
	rig.replyAgain(t, project, passedBy)
	readPast(passed)
	want[passedBy] = lines(true, passed)
	exec("leave the time of the conversations alone", `delete from user_agent_reply_read where login = $1`)
	want[byConversation], want[readOn] = lines(false), lines(true, later)

	byID, listed := begin()
	exec("read a reply by its id", `insert into user_agent_reply_read (login, session_id, reply_id) values ($1, $2, $3)`, session, listed)
	want[byID] = lines(false)

	before, after := rig.issueMessage(t, rig.issue(t, project), "first wick"), rig.issueMessage(t, rig.issue(t, project), "last wick")
	rig.dismiss(t, "a message on an issue", before)
	dismissed, _ := begin()
	rig.dismiss(t, "a direct message to an agent", dismissed)
	rig.dismiss(t, "a message on an issue", after)
	want[dismissed] = []string{"marks, dismissed true", "the agent's conversations, unread false", "threads dismissed"}

	answered, count := rig.conversationsListed(t)
	for _, thread := range []string{before, after} {
		delete(answered, thread)
	}
	for _, root := range slices.Sorted(maps.Keys(want)) {
		slices.Sort(answered[root])
		if !slices.Equal(answered[root], want[root]) {
			t.Errorf("the lists say of %s\n%s\nwant\n%s", root, strings.Join(answered[root], "\n"), strings.Join(want[root], "\n"))
		}
		delete(answered, root)
	}
	if len(answered) != 0 {
		t.Errorf("the lists name %q too", answered)
	}
	if count != 3 {
		t.Errorf("the agent has %d unread replies, want 3, of %s, %s and %s", count, byNothing, readOn, passedBy)
	}

	pages := "/api/v2/me/threads?kind=reply,agent&state=dismissed&limit=1"
	position := map[string]string{}
	for _, row := range readList[apitest.MyThreadsV2](t, rig, "/api/v2/me/threads?kind=reply,agent&state=dismissed").Items {
		position[row.ThreadID] = apiinbox.MyRepliesCursorOfForTest(row)
	}
	for query, thread := range map[string]string{
		"": after, "&before=" + position[after]: dismissed, "&before=" + position[dismissed]: before, "&before=" + position[before]: "",
		"&after=" + position[before]: dismissed, "&after=" + position[dismissed]: after, "&after=" + position[before] + "&before=" + position[after]: dismissed,
	} {
		rows := readList[apitest.MyThreadsV2](t, rig, pages+query).Items
		if thread == "" && len(rows) != 0 || thread != "" && (len(rows) != 1 || rows[0].ThreadID != thread) {
			t.Errorf("the page%s of the dismissed threads holds %+v, want %q", query, rows, thread)
		}
	}
}

const narrowReader = "a token that sees the public project alone"

func (rig seenRig) conversation(t *testing.T, writers ...string) (root string, replies []string) {
	t.Helper()
	begun := testserver.DatabaseNow(t, rig.database.Pool).Add(-time.Hour)
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body, created_at)
		values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Is it lit?', $3) returning id::text`,
		seenSessions[countsPublicProject], seenReader, begun).Scan(&root); err != nil {
		t.Fatalf("begin a conversation: %v", err)
	}
	for index, writer := range writers {
		replies = append(replies, testserver.WriteAgentReply(t, rig.database.Pool, root, "session", writer, begun.Add(time.Duration(index+1)*time.Minute)))
	}
	return root, replies
}

func (rig seenRig) narrowToken(t *testing.T) seenRig {
	t.Helper()
	token := rig.personalToken(t)
	apitest.SeedExec(t, rig.database, narrowReader, `update agent_tokens set projects = $1 where owner = $2`, []string{countsPublicProject}, seenReader)
	return token
}

func (rig seenRig) writeMark(t *testing.T, method, path string, body map[string]any) {
	t.Helper()
	apitest.WantStatus(t, method+" "+path, rig.send(t, method, path, body), http.StatusOK)
}

func (rig seenRig) readReplies(t *testing.T, replies ...string) {
	t.Helper()
	rig.writeMark(t, http.MethodPatch, "/api/v2/me/marks/agent/"+seenSessions[countsPublicProject], map[string]any{"read_replies": replies})
}

func (rig seenRig) unreadIn(t *testing.T, root string) []string {
	t.Helper()
	for _, row := range readList[apitest.MyThreadsV2](t, rig, "/api/v2/me/threads?kind=agent&state=inbox").Items {
		if row.ThreadID == root {
			return row.UnreadReplyIDs
		}
	}
	t.Fatalf("the Inbox holds no conversation %s", root)
	return nil
}

func (rig seenRig) wantUnread(t *testing.T, when, root string, want ...string) {
	t.Helper()
	if unread := rig.unreadIn(t, root); !slices.Equal(unread, want) {
		t.Errorf("%s, the replies %q are unread, want %q", when, unread, want)
	}
	if apart := storetest.ConversationsApart(t, rig.database); len(apart) != 0 {
		t.Errorf("%s, the older tables differ from user_threads for %q", when, apart)
	}
}

// TestAReadStopsBeforeTheFirstReplyThatWasNotShown: a person reads a conversation up to the first reply that no page showed
// them, whatever they read after it or at the same time.
func TestAReadStopsBeforeTheFirstReplyThatWasNotShown(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, replies := rig.conversation(t, agent, agent, agent)
	rig.readReplies(t, replies[2])
	rig.wantUnread(t, "after a read of the third reply alone", root, replies...)
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a read of the first reply too", root, replies[1:]...)
	rig.readReplies(t, replies[1], replies[2])
	rig.wantUnread(t, "after a read of each", root)

	storedAt := func(post string) (at time.Time) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, post).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	together, replies := rig.conversation(t, agent)
	replies = append(replies, testserver.WriteAgentReply(t, rig.database.Pool, together, "session", agent, storedAt(replies[0])))
	slices.Sort(replies)
	for _, reply := range replies {
		rig.readReplies(t, reply)
		rig.wantUnread(t, "after a read of one of two replies of the same time", together, replies...)
	}
	rig.readReplies(t, replies...)
	rig.wantUnread(t, "after a read of both replies of the same time", together)

	clearUpTo := func(post string) {
		t.Helper()
		rig.writeMark(t, http.MethodPut, "/api/v1/me/agents/"+agent+"/state", map[string]any{"cleared_before": storedAt(post).UTC().Format(time.RFC3339Nano)})
	}
	cleared, replies := rig.conversation(t, agent, agent, agent)
	clearUpTo(replies[1])
	rig.wantUnread(t, "after a Clear of the first two", cleared, replies[2])
	rig.readReplies(t, replies[2])
	clearUpTo(cleared)
	rig.wantUnread(t, "after a read of the third and a Clear that moved back", cleared)

	alone, replies := rig.conversation(t, agent, agent, agent)
	clearUpTo(replies[1])
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a Clear of the first two and a read of the first", alone, replies[2])
	clearUpTo(alone)
	rig.wantUnread(t, "after a read of a cleared reply and a Clear that moved back", alone, replies...)
}

// TestAReplyThePersonMayNotReadIsNoGap: a reply that the person may not read holds back no later one, and is read with it.
func TestAReplyThePersonMayNotReadIsNoGap(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, replies := rig.conversation(t, agent, seenSessions[countsPrivateProject], agent)
	rig.makePrivate(t)
	rig.wantUnread(t, "while the person reads each project", root, replies...)
	rig.revoke(t)
	rig.wantUnread(t, "while the second reply is hidden", root, replies[0], replies[2])
	rig.readReplies(t, replies[0], replies[2])
	rig.wantUnread(t, "after a read of what the person may read", root)
	testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
	rig.wantUnread(t, "after the person may read the second reply", root)
}

// TestAReplyOfASecondAgentHoldsNothingUp: the page shows the replies of every agent, and a write by id names only those of the
// conversation's own. An older reply of a second agent is read with them, and a later one is not.
func TestAReplyOfASecondAgentHoldsNothingUp(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent, second := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	root, replies := rig.conversation(t, second, agent)
	rig.wantUnread(t, "before a read", root, replies...)
	rig.readReplies(t, replies[1])
	rig.wantUnread(t, "after a read of the agent's reply", root)
	var listed []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(reply_id::text) from user_agent_reply_read where login = $1`, seenReader).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	slices.Sort(listed)
	if want := slices.Sorted(slices.Values(replies)); !slices.Equal(listed, want) {
		t.Errorf("the list for an older build holds %q, want %q", listed, want)
	}

	root, replies = rig.conversation(t, agent, second)
	rig.readReplies(t, replies[0])
	rig.wantUnread(t, "after a read of the agent's reply before the one of a second agent", root, replies[1])
}

// TestAReadThroughANarrowCredentialLeavesWhatItHid: a reply that the person may read and their token may not stays unread,
// whatever the token marks, and so does each later one. What the token posts is a post of an agent in the person's name, and no
// reply of their own, so it reads nothing.
func TestAReadThroughANarrowCredentialLeavesWhatItHid(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent, hidden := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	rig.makePrivate(t)
	narrow := rig.narrowToken(t)
	for name, mark := range map[string]struct {
		write func(t *testing.T, root string, replies []string)
		reads int
	}{
		"a mark-all": {func(t *testing.T, _ string, _ []string) {
			narrow.writeMark(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{
				"read_through": testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "kind": []string{"agent"}})
		}, 1},
		"a reply": {func(t *testing.T, root string, _ []string) {
			apitest.WantStatus(t, "the reply", narrow.send(t, http.MethodPost, "/api/v1/agents/"+agent+"/messages",
				map[string]any{"body": "Thank you.", "delivery": "btw", "in_reply_to": root}), http.StatusCreated)
		}, 0},
		"a read by id": {func(t *testing.T, _ string, replies []string) { narrow.readReplies(t, replies[0], replies[2]) }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			root, replies := rig.conversation(t, agent, hidden, agent)
			if unread := narrow.unreadIn(t, root); !slices.Equal(unread, []string{replies[0], replies[2]}) {
				t.Fatalf("the token finds the replies %q unread, want %q", unread, []string{replies[0], replies[2]})
			}
			mark.write(t, root, replies)
			rig.wantUnread(t, "after "+name+" through the token", root, replies[mark.reads:]...)
		})
	}
}

// passUnread leaves replies of a conversation unread, and moves the time up to which the person read it past them.
func (rig seenRig) passUnread(t *testing.T, root string, replies ...string) {
	t.Helper()
	apitest.SeedChange(t, rig.database, "read the conversation past the replies", `update user_threads set read_through = now(), passed_unread_replies = $3::uuid[]
		where login = $1 and thread_id = $2`, seenReader, root, replies)
	apitest.SeedExec(t, rig.database, "leave the replies out of the older list", `delete from user_agent_reply_read where login = $1 and reply_id = any($2::uuid[])`, seenReader, replies)
}

// TestAReplyThatIsKeptUnreadIsReadByWhoeverMayReadIt: each mark of a person that covers a reply in passed_unread_replies takes it off,
// and a mark through a token that may not read the reply leaves it there.
func TestAReplyThatIsKeptUnreadIsReadByWhoeverMayReadIt(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent, hidden := seenSessions[countsPublicProject], seenSessions[countsPrivateProject]
	rig.makePrivate(t)
	narrow := rig.narrowToken(t)
	markAll := func(by seenRig) func(t *testing.T, _ string, _ []string) {
		return func(t *testing.T, _ string, _ []string) {
			by.writeMark(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{
				"read_through": testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "kind": []string{"agent"}})
		}
	}
	dismissAndRestore := func(by seenRig) func(t *testing.T, root string, _ []string) {
		return func(t *testing.T, root string, replies []string) {
			unread := by.unreadIn(t, root)
			by.writeMark(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{
				"kind": "message", "id": root, "dismissed": true, "newest_reply": replies[2], "unread_replies": unread}}})
			by.writeMark(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{"kind": "message", "id": root, "dismissed": false}}})
		}
	}
	whileCleared := func(write func(t *testing.T, root string, replies []string)) func(t *testing.T, root string, replies []string) {
		clearUpTo := func(t *testing.T, at time.Time) {
			t.Helper()
			rig.writeMark(t, http.MethodPut, "/api/v1/me/agents/"+agent+"/state", map[string]any{"cleared_before": at.UTC().Format(time.RFC3339Nano)})
		}
		return func(t *testing.T, root string, replies []string) {
			now := testserver.DatabaseNow(t, rig.database.Pool)
			clearUpTo(t, now)
			write(t, root, replies)
			clearUpTo(t, now.Add(-24*time.Hour))
		}
	}
	for name, mark := range map[string]struct {
		write func(t *testing.T, root string, replies []string)
		left  []int
	}{
		"no mark":                           {func(*testing.T, string, []string) {}, []int{0, 1}},
		"a read of the first":               {func(t *testing.T, _ string, replies []string) { rig.readReplies(t, replies[0]) }, []int{1}},
		"a read of the first by the token":  {func(t *testing.T, _ string, replies []string) { narrow.readReplies(t, replies[0]) }, []int{1}},
		"a read of the third once more":     {func(t *testing.T, _ string, replies []string) { rig.readReplies(t, replies[2]) }, []int{0, 1}},
		"a mark-all":                        {markAll(rig), nil},
		"a mark-all by the token":           {markAll(narrow), []int{1}},
		"a dismissal and its end":           {dismissAndRestore(rig), nil},
		"a dismissal by the token, its end": {dismissAndRestore(narrow), []int{1}},
		"a reply of the person": {func(t *testing.T, root string, _ []string) {
			apitest.WantStatus(t, "the reply", rig.send(t, http.MethodPost, "/api/v1/agents/"+agent+"/messages",
				map[string]any{"body": "Thank you.", "delivery": "btw", "in_reply_to": root}), http.StatusCreated)
		}, nil},
		"a Clear that moves back": {whileCleared(func(*testing.T, string, []string) {}), []int{0, 1}},
		"a read of the first under a Clear that moves back": {whileCleared(func(t *testing.T, _ string, replies []string) {
			rig.readReplies(t, replies[0])
		}), []int{1}},
		"a read of a newer reply under a Clear that moves back": {whileCleared(func(t *testing.T, root string, _ []string) {
			rig.readReplies(t, testserver.WriteAgentReply(t, rig.database.Pool, root, "session", agent, testserver.DatabaseNow(t, rig.database.Pool)))
		}), nil},
		"a dismissal by the token, its end, under a Clear that moves back": {whileCleared(dismissAndRestore(narrow)), []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			root, replies := rig.conversation(t, agent, hidden, agent)
			rig.readReplies(t, replies[0])
			rig.passUnread(t, root, replies[0], replies[1])
			mark.write(t, root, replies)
			var left, seen []string
			for _, index := range mark.left {
				left = append(left, replies[index])
				if index != 1 {
					seen = append(seen, replies[index])
				}
			}
			if unread := rig.unreadIn(t, root); !slices.Equal(unread, left) {
				t.Errorf("after %s the person finds %q unread, want %q", name, unread, left)
			}
			if unread := narrow.unreadIn(t, root); !slices.Equal(unread, seen) {
				t.Errorf("after %s the token finds %q unread, want %q", name, unread, seen)
			}
		})
	}
}

// TestALateReplyIsUnread: a reply that is stored with a time up to which the person read the conversation is unread, and what
// they read after it stays read.
func TestALateReplyIsUnread(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	agent := seenSessions[countsPublicProject]
	root, _ := rig.conversation(t)
	slow := apitest.BeginGateHold(t, rig.database, "the reply that is stored last")
	at := testserver.DatabaseNow(t, slow.Tx)
	second := testserver.WriteAgentReply(t, rig.database.Pool, root, "session", agent, at.Add(time.Microsecond))
	rig.readReplies(t, second)
	rig.wantUnread(t, "after a read of the reply that was stored first", root)
	first := testserver.WriteAgentReply(t, slow.Tx, root, "session", agent, at)
	slow.Commit(t)
	rig.wantUnread(t, "after an earlier reply was stored", root, first)
}

// TestAMarkWaitsForAReplyThatIsBeingStored: a mark reads the replies of a conversation after it holds the first post, so a
// reply that is stored at the same time is unread.
func TestAMarkWaitsForAReplyThatIsBeingStored(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]struct {
		dismissed    bool
		method, path string
		body         func(seed apitest.InboxReadSeed) map[string]any
	}{
		"a restore": {true, http.MethodPost, "/api/v1/me/inbox/dismiss", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"threads": []string{apiinbox.InboxDismissAgentPrefixForTest + seed.Agent}, "restore": true}
		}},
		"a read by id": {false, http.MethodPatch, "/api/v2/me/marks/agent/s1", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_replies": []string{seed.AgentReply}}
		}},
		"a read by id on the state of the agent": {false, http.MethodPut, "/api/v1/me/agents/s1/state", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_replies": []string{seed.AgentReply}}
		}},
		"a mark-all": {false, http.MethodPost, "/api/v1/me/inbox/read", func(seed apitest.InboxReadSeed) map[string]any {
			return map[string]any{"read_through": seed.Cutoff.UTC().Format(time.RFC3339Nano), "kind": []string{"agent"}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := testserver.SeedHeldInboxRead(t)
			if mark.dismissed {
				testserver.DismissRows(t, seed.Handler, seed.Database, "alice", apiinbox.InboxDismissAgentPrefixForTest+seed.Agent)
			}
			storing := apitest.BeginGateHold(t, seed.Database, "the reply that is being stored")
			reply := testserver.WriteAgentReply(t, storing.Tx, seed.AgentReply, "session", "s1", seed.Cutoff.Add(-time.Microsecond))
			answered := apitest.ServeRequest(t, seed.Handler, mark.method, mark.path, mark.body(seed), "alice")
			apitest.AwaitInboxRowAttempt(t, seed.Trace, apiinbox.InboxDismissLockAgentRootsForTest)
			storing.Commit(t)
			apitest.WantStatus(t, name, apitest.AwaitResponse(t, answered), http.StatusOK)

			alice := seenRig{handler: seed.Handler, database: seed.Database, asAgent: func(method, path string, body any) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, seed.Handler, method, path, body, "alice")
			}}
			alice.wantUnread(t, "after "+name+" that waited for the reply", seed.Agent, reply)
		})
	}
}
