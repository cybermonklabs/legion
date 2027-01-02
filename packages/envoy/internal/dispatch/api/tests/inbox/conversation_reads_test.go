//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

// conversationsListed is what each list says of the reader's conversations with the agent of the public project, one line for
// each list that names the conversation.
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
// they read its conversation, or by its id, and each list that names a conversation says the same of it.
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

	byAgent, _ := begin()
	exec("read the agent", `insert into user_agent_read (login, session_id, read_through) values ($1, $2, now())`, session)
	want[byAgent] = lines(false)

	byNothing, unread := begin()
	want[byNothing] = lines(true, unread)

	byConversation, _ := begin()
	readOn, _ := begin()
	later := rig.replyAgain(t, project, readOn)
	exec("read two conversations", `insert into user_threads (login, thread_id, kind, agent_session_id, read_through)
		select $1, reply.reply_to, 'comment', $2, min(reply.created_at) from comments reply where reply.reply_to = any($3::uuid[]) group by reply.reply_to`,
		session, []string{byConversation, readOn})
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
	if count != 2 {
		t.Errorf("the agent has %d unread replies, want 2, of %s and %s", count, byNothing, readOn)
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
