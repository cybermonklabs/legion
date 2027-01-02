//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type plantedReply struct {
	ID, Body string
	At       time.Time
	hidden   bool
}

type plantedConversation struct {
	name, root, ownAnswer string
	begun                 time.Time
	replies               []plantedReply
}

type conversationOwner struct {
	login, session, broadcast string
	readsHidden               bool
	conversations             []plantedConversation
}

type conversationRow struct {
	ThreadID       string   `json:"thread_id"`
	Kind           string   `json:"kind"`
	Unread         bool     `json:"unread"`
	UnreadCount    int      `json:"unread_count"`
	UnreadReplyIDs []string `json:"unread_reply_ids"`
	DismissedAt    string   `json:"dismissed_at"`
	Reply          struct {
		ID        string    `json:"id"`
		FirstLine string    `json:"first_line"`
		CreatedAt time.Time `json:"created_at"`
	} `json:"reply"`
}

const (
	hiddenWroteLast    = "the hidden agent wrote last"
	hiddenWroteAlone   = "the hidden agent alone wrote"
	hiddenWroteBetween = "the hidden agent wrote between"
	anotherWroteLast   = "another visible agent wrote last"
	nobodyWrote        = "nobody wrote"
	hiddenReplyWord    = "hiddenreplyword"
)

func plantConversations(t *testing.T, f *routedrives.SightFixture, listener *apitest.RoleRouteListener, owner *conversationOwner, base time.Time) {
	t.Helper()
	const other = "session-of-another-visible-agent"
	apitest.SeedExec(t, f.Rig.Database, "place the visible agents in SEEN",
		`insert into session_projects (session_id, project_key) select unnest($1::text[]), $2 on conflict do nothing`, []string{owner.session, other}, apitest.SightSeen)
	for _, successor := range []string{f.HiddenSession, other} {
		listener.Replace(owner.session, successor)
	}
	replies := testserver.RoleRouteReplies{Listener: listener, Handler: f.Rig.Handler, Database: f.Rig.Database}
	place := func(response *httptest.ResponseRecorder, what string, minute int) (model.Message, time.Time) {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s, want 201", what, response.Code, response.Body.String())
		}
		message, at := apitest.DecodeBody[model.Message](t, response), base.Add(time.Duration(minute)*time.Minute)
		facts.ExecItems(t, f.Rig.Database.Pool, `update comments set created_at = $2 where id = $1`, message.ID, at)
		return message, at
	}
	type writing struct {
		session string
		minute  int
	}
	for minute, planted := range []struct {
		name    string
		replies []writing
	}{
		{hiddenWroteLast, []writing{{owner.session, 13}, {f.HiddenSession, 20}}},
		{hiddenWroteAlone, []writing{{f.HiddenSession, 21}}},
		{hiddenWroteBetween, []writing{{owner.session, 10}, {f.HiddenSession, 11}, {owner.session, 12}}},
		{anotherWroteLast, []writing{{owner.session, 14}, {other, 15}}},
		{nobodyWrote, nil},
	} {
		asked := map[string]any{"body": "What about " + planted.name + "?", "delivery": "steer"}
		root, begun := place(apitest.PostAgentMessage(t, f.Rig.Handler, owner.session, asked, owner.login), owner.login+" asks "+owner.session, minute)
		if sent := testserver.SettledMessageDelivery(t, f.Rig.Database, root.ID, 1); sent.State != "sent" || sent.SessionID != owner.session {
			t.Fatalf("the question about %s = %#v, want one attempt sent to %s", planted.name, sent, owner.session)
		}
		conversation := plantedConversation{name: planted.name, root: root.ID, begun: begun}
		for answered, by := range planted.replies {
			body := fmt.Sprintf("Minute %d.", by.minute)
			if by.session == f.HiddenSession {
				body = fmt.Sprintf("Minute %d: %s.", by.minute, hiddenReplyWord)
			}
			reply, at := place(replies.ReplyMessage(t, root, by.session, map[string]any{"body": body}, answered > 0), by.session+" answers", by.minute)
			if reply.Author.ID != by.session {
				t.Fatalf("the answer of %s is by %s", by.session, reply.Author.ID)
			}
			conversation.replies = append(conversation.replies, plantedReply{reply.ID, body, at, by.session == f.HiddenSession})
		}
		owner.conversations = append(owner.conversations, conversation)
	}
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
		with sent as (insert into broadcasts (author, body, delivery) select author, 'What about it?', 'steer' from comments where id = $1 returning id)
		update comments set broadcast_id = sent.id from sent where author->>'id' = $2 and direct_session_id = $3 and reply_to is null returning broadcast_id::text`,
		owner.conversations[0].root, owner.login, owner.session).Scan(&owner.broadcast); err != nil {
		t.Fatalf("make the questions of %s one broadcast: %v", owner.login, err)
	}
}

func (owner *conversationOwner) firstReplyRead(conversation plantedConversation) bool {
	return len(conversation.replies) > 0 && (owner.readsHidden || !conversation.replies[0].hidden)
}

func (owner *conversationOwner) read(conversation plantedConversation) []plantedReply {
	return slices.DeleteFunc(slices.Clone(conversation.replies), func(reply plantedReply) bool { return reply.hidden && !owner.readsHidden })
}

func (owner *conversationOwner) named(t *testing.T, name string) plantedConversation {
	t.Helper()
	at := slices.IndexFunc(owner.conversations, func(conversation plantedConversation) bool { return conversation.name == name })
	if at < 0 {
		t.Fatalf("no conversation is named %q", name)
	}
	return owner.conversations[at]
}

func (owner *conversationOwner) hiddenIDs() []string {
	var ids []string
	for _, conversation := range owner.conversations {
		for _, reply := range conversation.replies {
			if reply.hidden && !owner.readsHidden {
				ids = append(ids, reply.ID)
			}
		}
	}
	return ids
}

func replyIDs(replies []plantedReply) []string {
	ids := []string{}
	for _, reply := range replies {
		ids = append(ids, reply.ID)
	}
	slices.Sort(ids)
	return ids
}

// TestAPersonsConversationsCountOnlyTheRepliesTheyMayRead: when an agent of HIDDEN replaces a visible agent and answers what a
// person had asked that one, its reply is no reply for a person off the project's list, in the rows, pages and counts of their
// Inbox, in the marks that they set or that their own answer sets, in the count of a broadcast's answers and in the conversation's
// own window. No position in the dismissed conversations tells them of it, and a member reads and marks every one. A conversation
// where nobody else wrote stands like one that nobody answered. The control makes the project public again, and both then read the
// same.
func TestAPersonsConversationsCountOnlyTheRepliesTheyMayRead(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.Server.URL, Relay: true,
	}), nil)
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	outsider := &conversationOwner{login: apitest.SightOutsider, session: "session-that-the-outsider-asks"}
	member := &conversationOwner{login: apitest.SightControl, session: "session-that-the-member-asks", readsHidden: true}
	owners := []*conversationOwner{outsider, member}

	ask := func(owner *conversationOwner, method, path string, body any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, method, path, body, owner.login)
		answered := response.Body.String()
		if response.Code != http.StatusOK {
			t.Fatalf("%s, %s %s with %v: %d %s, want 200", owner.login, method, path, body, response.Code, answered)
		}
		for _, id := range owner.hiddenIDs() {
			if strings.Contains(answered, id) {
				t.Errorf("%s %s names the hidden reply %s to %s", method, path, id, owner.login)
			}
		}
		if len(owner.conversations) > 0 && !owner.readsHidden && strings.Contains(answered, hiddenReplyWord) {
			t.Errorf("%s %s shows the hidden agent's words to %s", method, path, owner.login)
		}
		return answered
	}
	decode := func(text string, into any) {
		t.Helper()
		if err := json.Unmarshal([]byte(text), into); err != nil {
			t.Fatalf("decode %.300s: %v", text, err)
		}
	}
	unreadThreads := func(owner *conversationOwner) int {
		t.Helper()
		var read struct {
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}
		decode(ask(owner, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil), &read)
		return read.Counts.ThreadsUnread
	}
	before := map[string]int{}
	for _, owner := range owners {
		before[owner.login] = unreadThreads(owner)
		plantConversations(t, f, listener, owner, base)
	}

	list := func(owner *conversationOwner, state string, filled bool) map[string]map[string]conversationRow {
		t.Helper()
		lists := map[string]map[string]conversationRow{}
		keep := func(route string, rows []conversationRow) {
			lists[route] = map[string]conversationRow{}
			for _, row := range rows {
				if row.Kind == "agent" {
					lists[route][row.ThreadID] = row
				}
			}
		}
		var v1 struct {
			Rows []conversationRow `json:"rows"`
		}
		path := "/api/v1/me/replies?kind=agent&state=" + state
		decode(ask(owner, http.MethodGet, path, nil), &v1)
		keep(path, v1.Rows)
		positions := []string{""}
		if state == "dismissed" && filled {
			positions = append(positions, "&after=2000-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000",
				"&before="+time.Now().UTC().Add(time.Hour).Format(time.RFC3339)+",00000000-0000-4000-8000-000000000000")
		}
		for _, position := range positions {
			var v2 struct {
				Items []conversationRow `json:"items"`
			}
			path = "/api/v2/me/threads?kind=agent&state=" + state + position
			decode(ask(owner, http.MethodGet, path, nil), &v2)
			keep(path, v2.Items)
		}
		if state != "dismissed" {
			var inbox struct {
				Items []struct {
					Thread *conversationRow `json:"thread"`
				} `json:"items"`
			}
			path = "/api/v2/me/inbox?state=" + state
			decode(ask(owner, http.MethodGet, path, nil), &inbox)
			var rows []conversationRow
			for _, item := range inbox.Items {
				if item.Thread != nil {
					rows = append(rows, *item.Thread)
				}
			}
			keep(path, rows)
		}
		return lists
	}
	wantLists := func(when string, owner *conversationOwner, state string, unread bool, names ...string) {
		t.Helper()
		for route, rows := range list(owner, state, len(names) > 0) {
			listed := 0
			for _, name := range names {
				conversation := owner.named(t, name)
				replies := owner.read(conversation)
				if len(replies) == 0 {
					continue
				}
				listed++
				row, held := rows[conversation.root]
				if !held {
					t.Errorf("%s, %s of %s leaves out the conversation where %s", when, route, owner.login, name)
					continue
				}
				newest, ids := replies[len(replies)-1], []string{}
				if unread {
					ids = replyIDs(replies)
				}
				slices.Sort(row.UnreadReplyIDs)
				if row.Reply.ID != newest.ID || row.Reply.FirstLine != newest.Body || !row.Reply.CreatedAt.Equal(newest.At) || row.Unread != unread ||
					row.UnreadCount != len(ids) || !slices.Equal(row.UnreadReplyIDs, ids) {
					t.Errorf("%s, %s of %s answers %+v for the conversation where %s, want the newest reply %+v and the unread ones %v", when, route, owner.login, row, name, newest, ids)
				}
			}
			if len(rows) != listed {
				t.Errorf("%s, %s of %s lists %d conversations, want %d: %v", when, route, owner.login, len(rows), listed, slices.Sorted(maps.Keys(rows)))
			}
		}
	}
	wantCounts := func(when string, owner *conversationOwner, unread ...string) {
		t.Helper()
		threads, replies := 0, 0
		for _, name := range unread {
			if read := owner.read(owner.named(t, name)); len(read) > 0 {
				threads, replies = threads+1, replies+len(read)
			}
		}
		if got := unreadThreads(owner) - before[owner.login]; got != threads {
			t.Errorf("%s, the Inbox of %s counts %d unread conversations, want %d", when, owner.login, got, threads)
		}
		var states map[string]struct {
			UnreadReplies int `json:"unread_replies"`
		}
		decode(ask(owner, http.MethodGet, "/api/v1/me/agents/state", nil), &states)
		if got := states[owner.session].UnreadReplies; got != replies {
			t.Errorf("%s, the state of the agent of %s counts %d unread replies, want %d", when, owner.login, got, replies)
		}
		var mark struct {
			UnreadReplies *int `json:"unread_replies"`
		}
		decode(ask(owner, http.MethodGet, "/api/v2/me/marks/agent/"+owner.session, nil), &mark)
		if mark.UnreadReplies == nil || *mark.UnreadReplies != replies {
			t.Errorf("%s, the mark of the agent of %s counts %v unread replies, want %d", when, owner.login, mark.UnreadReplies, replies)
		}
	}
	wantWindow := func(when string, owner *conversationOwner, unread bool) {
		t.Helper()
		moved := func(conversation plantedConversation) time.Time {
			at := conversation.begun
			for _, reply := range owner.read(conversation) {
				at = reply.At
			}
			return at
		}
		var want []string
		ordered := slices.SortedFunc(slices.Values(owner.conversations), func(a, b plantedConversation) int { return moved(b).Compare(moved(a)) })
		var wantUnread []string
		for _, conversation := range ordered {
			replies := owner.read(conversation)
			ids := replyIDs(replies)
			if conversation.ownAnswer != "" {
				ids = append(ids, conversation.ownAnswer)
				slices.Sort(ids)
			}
			line := fmt.Sprintf("%s: unread %t, replies %v", conversation.name, unread && len(replies) > 0, ids)
			want = append(want, line)
			if unread && len(replies) > 0 {
				wantUnread = append(wantUnread, line)
			}
		}
		type message struct {
			ID string `json:"id"`
		}
		names := map[string]string{}
		for _, conversation := range owner.conversations {
			names[conversation.root] = conversation.name
		}
		line := func(root message, replies []message, unread bool) string {
			ids := []string{}
			for _, reply := range replies {
				ids = append(ids, reply.ID)
			}
			slices.Sort(ids)
			return fmt.Sprintf("%s: unread %t, replies %v", names[root.ID], unread, ids)
		}
		path := "/api/v1/agents/" + owner.session + "/messages"
		var v1 []struct {
			Message message   `json:"message"`
			Replies []message `json:"replies"`
			Unread  bool      `json:"unread"`
		}
		decode(ask(owner, http.MethodGet, path, nil), &v1)
		var got []string
		for _, row := range v1 {
			got = append(got, line(row.Message, row.Replies, row.Unread))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, %s answers %s\n%s\nwant\n%s", when, path, owner.login, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for query, want := range map[string][]string{"": want, "?unread=true": wantUnread} {
			path := "/api/v2/agents/" + owner.session + "/messages" + query
			var v2 struct {
				Items []struct {
					message
					Replies []message `json:"replies"`
					Unread  bool      `json:"unread"`
				} `json:"items"`
				Total int `json:"total"`
			}
			decode(ask(owner, http.MethodGet, path, nil), &v2)
			var got []string
			for _, row := range v2.Items {
				got = append(got, line(row.message, row.Replies, row.Unread))
			}
			if !slices.Equal(got, want) || v2.Total != len(want) {
				t.Errorf("%s, %s answers %s a total of %d and\n%s\nwant %d and\n%s", when, path, owner.login, v2.Total, strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
			}
		}
	}
	wantAttempts := func(when string, owner *conversationOwner) {
		t.Helper()
		for _, conversation := range owner.conversations {
			path := "/api/v2/messages/" + conversation.root
			var message struct {
				Deliveries []struct {
					Reply *string `json:"reply_id"`
				} `json:"deliveries"`
			}
			decode(ask(owner, http.MethodGet, path, nil), &message)
			answered := owner.firstReplyRead(conversation)
			if len(message.Deliveries) != 1 || (message.Deliveries[0].Reply != nil) != answered || answered && *message.Deliveries[0].Reply != conversation.replies[0].ID {
				t.Errorf("%s, %s answers %s the attempts %+v for the question where %s, want one that has its first reply: %t", when, path, owner.login, message.Deliveries, conversation.name, answered)
			}
		}
	}
	wantBroadcast := func(when string, owner *conversationOwner) {
		t.Helper()
		type summary struct {
			ID         string `json:"id"`
			Recipients int    `json:"recipients"`
			Replies    int    `json:"replies"`
		}
		want := summary{ID: owner.broadcast, Recipients: len(owner.conversations)}
		for _, conversation := range owner.conversations {
			if owner.firstReplyRead(conversation) {
				want.Replies++
			}
		}
		var listed struct {
			Items []summary `json:"items"`
		}
		decode(ask(owner, http.MethodGet, "/api/v2/broadcasts", nil), &listed)
		if !slices.Contains(listed.Items, want) {
			t.Errorf("%s, the broadcasts of %s are %+v, want %+v among them", when, owner.login, listed.Items, want)
		}
	}
	marked := func(owner *conversationOwner) []string {
		t.Helper()
		var ids []string
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(reply_id::text order by reply_id::text), '{}') from user_agent_reply_read where login = $1`,
			model.CanonicalLogin(owner.login)).Scan(&ids); err != nil {
			t.Fatalf("read the marks of %s: %v", owner.login, err)
		}
		return ids
	}
	wantMarked := func(when string, owner *conversationOwner, names ...string) {
		t.Helper()
		var replies []plantedReply
		for _, name := range names {
			conversation := owner.named(t, name)
			if read := owner.read(conversation); len(read) > 0 {
				upTo := read[len(read)-1].At
				replies = append(replies, slices.DeleteFunc(slices.Clone(conversation.replies), func(reply plantedReply) bool { return reply.At.After(upTo) })...)
			}
		}
		if got, want := marked(owner), replyIDs(replies); !slices.Equal(got, want) {
			t.Errorf("%s, %s has marked the replies %v as read, want %v", when, owner.login, got, want)
		}
	}
	reset := func(owner *conversationOwner) {
		t.Helper()
		for _, rows := range []string{"user_agent_reply_read where", "user_threads where agent_session_id is not null and", "user_agents where"} {
			apitest.SeedExec(t, f.Rig.Database, "forget the marks of "+owner.login, `delete from `+rows+` login = $1`, model.CanonicalLogin(owner.login))
		}
	}
	all := []string{hiddenWroteLast, hiddenWroteAlone, hiddenWroteBetween, anotherWroteLast, nobodyWrote}
	readAll := func(when string) {
		t.Helper()
		for _, owner := range owners {
			for _, state := range []string{"inbox", "unread"} {
				wantLists(when, owner, state, true, all...)
			}
			wantCounts(when, owner, all...)
			wantWindow(when, owner, true)
			wantAttempts(when, owner)
			wantBroadcast(when, owner)
		}
	}
	readAll("while HIDDEN is private")

	through := base.Add(16 * time.Minute).Format(time.RFC3339Nano)
	answeredBy16 := map[string][]string{
		outsider.login: {hiddenWroteLast, hiddenWroteBetween, anotherWroteLast},
		member.login:   {hiddenWroteBetween, anotherWroteLast},
	}
	for _, write := range []struct {
		name, path, field string
		body              map[string]any
		dismisses         bool
	}{
		{"mark the Inbox read", "/api/v1/me/inbox/read", "marked", map[string]any{"read_through": through}, false},
		{"mark the conversations read", "/api/v1/me/inbox/read-by-type", "marked", map[string]any{"read_through": through, "type": []string{"agent"}}, false},
		{"dismiss the Inbox", "/api/v1/me/inbox/dismiss", "dismissed", map[string]any{"dismiss_through": through}, true},
		{"dismiss the conversations", "/api/v1/me/inbox/dismiss-by-type", "dismissed", map[string]any{"dismiss_through": through, "type": []string{"agent"}}, true},
	} {
		for _, owner := range owners {
			taken := answeredBy16[owner.login]
			rest := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return slices.Contains(taken, name) })
			answer := map[string]any{}
			decode(ask(owner, http.MethodPost, write.path, write.body), &answer)
			if answer[write.field] != float64(len(taken)) {
				t.Errorf("%s as %s answers %v, want %d", write.name, owner.login, answer, len(taken))
			}
			when := "after " + write.name
			wantMarked(when, owner, taken...)
			wantLists(when, owner, "unread", true, rest...)
			wantCounts(when, owner, rest...)
			if write.dismisses {
				wantLists(when, owner, "inbox", true, rest...)
				wantLists(when, owner, "dismissed", false, taken...)
			}
			reset(owner)
		}
	}

	drawn := func(owner *conversationOwner, name string) (newest string, unread []string) {
		t.Helper()
		replies := owner.read(owner.named(t, name))
		if len(replies) == 0 {
			return "00000000-0000-4000-8000-0000000000ff", []string{}
		}
		return replies[len(replies)-1].ID, replyIDs(replies)
	}
	type marking struct {
		name    string
		dismiss func(root, newest string, unread []string) (method, path string, body any)
		restore func(root string) (method, path string, body any)
	}
	for _, by := range []marking{
		{"v1", func(root, newest string, unread []string) (string, string, any) {
			row := "agent:" + root
			return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{row},
				"seen_replies": map[string]any{row: map[string]any{"newest_reply": newest, "unread_replies": unread}}}
		}, func(root string) (string, string, any) {
			return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{"agent:" + root}, "restore": true}
		}},
		{"v2", func(root, newest string, unread []string) (string, string, any) {
			return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{"kind": "message", "id": root, "dismissed": true, "newest_reply": newest, "unread_replies": unread}}}
		}, func(root string) (string, string, any) {
			return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{"kind": "message", "id": root, "dismissed": false}}}
		}},
	} {
		for _, owner := range owners {
			unanswered := ""
			for _, name := range []string{nobodyWrote, hiddenWroteAlone, hiddenWroteLast, hiddenWroteBetween, anotherWroteLast} {
				conversation := owner.named(t, name)
				newest, unread := drawn(owner, name)
				method, path, body := by.dismiss(conversation.root, newest, unread)
				when := "after a dismissal by id on " + by.name
				if name == nobodyWrote || name == hiddenWroteAlone && !owner.readsHidden {
					response := apitest.DispatchRequest(t, f.Rig.Handler, method, path, body, owner.login)
					said := fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), conversation.root, "the conversation"))
					if name == nobodyWrote {
						unanswered = said
					} else if said != unanswered {
						t.Errorf("%s dismisses the conversation where %s on %s: %s, want as where nobody wrote: %s", owner.login, name, by.name, said, unanswered)
					}
					reset(owner)
					continue
				}
				if len(unread) > 1 {
					staleMethod, stalePath, staleBody := by.dismiss(conversation.root, newest, unread[:1])
					ask(owner, staleMethod, stalePath, staleBody)
					wantMarked("after a dismissal that leaves out an unread reply, on "+by.name, owner)
				}
				rest := slices.DeleteFunc(slices.Clone(all), func(other string) bool { return other == name })
				ask(owner, method, path, body)
				wantMarked(when, owner, name)
				wantLists(when, owner, "dismissed", false, name)
				wantLists(when, owner, "inbox", true, rest...)
				wantCounts(when, owner, rest...)
				method, path, body = by.restore(conversation.root)
				ask(owner, method, path, body)
				wantLists("after the restore on "+by.name, owner, "dismissed", false)
				wantCounts("after the restore on "+by.name, owner, rest...)
				reset(owner)
			}
		}
	}

	for _, owner := range owners {
		var want []string
		dismissed := map[string]time.Time{}
		for minute, name := range []string{anotherWroteLast, hiddenWroteAlone, hiddenWroteBetween} {
			conversation := owner.named(t, name)
			dismissed[name] = base.Add(time.Duration(30+minute) * time.Minute)
			apitest.SeedExec(t, f.Rig.Database, "a dismissal of a time when "+owner.login+" read every reply",
				`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				select $1, id, 'comment', direct_session_id, created_at, $3 from comments where id = $2`,
				model.CanonicalLogin(owner.login), conversation.root, dismissed[name])
			if len(owner.read(conversation)) > 0 {
				want = append(want, conversation.root)
			}
		}
		for position, start := range map[string]string{"before": "", "after": "2000-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000"} {
			const limit = 2
			var got []string
			for at, more := start, true; more; {
				path := fmt.Sprintf("/api/v2/me/threads?kind=agent&state=dismissed&limit=%d", limit)
				if at != "" {
					path += "&" + position + "=" + url.QueryEscape(at)
				}
				var page struct {
					Items []conversationRow `json:"items"`
				}
				decode(ask(owner, http.MethodGet, path, nil), &page)
				for _, row := range page.Items {
					got, at = append(got, row.ThreadID), row.DismissedAt+","+row.ThreadID
				}
				more = len(page.Items) == limit
			}
			if position == "before" {
				slices.Reverse(got)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s pages through their dismissed conversations with %s and finds %v, oldest first, want %v", owner.login, position, got, want)
			}
		}
		apitest.SeedExec(t, f.Rig.Database, "leave the dismissal of the conversation where "+hiddenWroteAlone+" as the newest",
			`update user_threads set dismissed_at = null where login = $1 and thread_id = $2`,
			model.CanonicalLogin(owner.login), owner.named(t, hiddenWroteBetween).root)
		for name, taken := range map[string]bool{anotherWroteLast: true, hiddenWroteAlone: owner.readsHidden, hiddenWroteBetween: false} {
			after := dismissed[name].Format(time.RFC3339Nano) + "," + uuid.Nil.String()
			response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/me/threads?kind=agent&state=dismissed&after="+url.QueryEscape(after), nil, owner.login)
			status := http.StatusOK
			if !taken {
				status = http.StatusBadRequest
			}
			if response.Code != status || !taken && apitest.ResponseCode(t, response) != "POSITION_INVALID" {
				t.Errorf("%s asks from the time on when the conversation where %s was dismissed: %d %s, want %d", owner.login, name, response.Code, response.Body.String(), status)
			}
			var mark struct {
				Dismissed bool `json:"dismissed"`
			}
			if decode(ask(owner, http.MethodGet, "/api/v2/me/marks/message/"+owner.named(t, name).root, nil), &mark); mark.Dismissed != taken {
				t.Errorf("%s reads the mark of the conversation where %s as dismissed: %t, want %t", owner.login, name, mark.Dismissed, taken)
			}
		}
		reset(owner)

		asked := slices.IndexFunc(owner.conversations, func(conversation plantedConversation) bool { return conversation.name == hiddenWroteBetween })
		response := apitest.PostAgentMessage(t, f.Rig.Handler, owner.session,
			map[string]any{"body": "Thank you.", "delivery": "steer", "in_reply_to": owner.conversations[asked].root}, owner.login)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s answers in the conversation where %s: %d %s, want 201", owner.login, hiddenWroteBetween, response.Code, response.Body.String())
		}
		owner.conversations[asked].ownAnswer = apitest.DecodeBody[model.Message](t, response).ID
		facts.ExecItems(t, f.Rig.Database.Pool, `update comments set created_at = $2 where id = $1`,
			owner.conversations[asked].ownAnswer, base.Add(9*time.Minute))
		wantMarked("after their own answer", owner, hiddenWroteBetween)
		reset(owner)
	}

	for _, owner := range owners {
		answered := owner.named(t, nobodyWrote)
		author, err := json.Marshal(map[string]any{"kind": "session", "id": owner.session, "act": map[string]any{"session": f.HiddenSession}})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedChange(t, f.Rig.Database, "an answer that a hidden session wrote in the name of the agent that was asked", `
			insert into comments (author, body, direct_session_id, reply_to, answers, created_at) values ($1::text::jsonb, 'In its name.', $2, $3::uuid, $3::uuid, $4)`,
			string(author), owner.session, answered.root, base.Add(50*time.Minute))
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		path := "/api/v2/agents/" + owner.session + "/messages"
		decode(ask(owner, http.MethodGet, path, nil), &page)
		if len(page.Items) == 0 || page.Items[0].ID != answered.root {
			t.Errorf("once somebody answered in the name of %s, %s gives %s the conversations %v, want %s first", owner.session, path, owner.login, page.Items, answered.root)
		}
		apitest.SeedChange(t, f.Rig.Database, "take the answer back", `delete from comments where reply_to = $1`, answered.root)
	}

	f.HiddenNoLonger(t)
	outsider.readsHidden = true
	readAll("once HIDDEN is public again")
}

// TestNoAttemptNamesAReplyThatItsReaderMayNotRead: an agent of HIDDEN replaces a visible agent and answers an attempt before the
// write that made the attempt has its answer. The answers to the send and to one more attempt are those of an attempt that nobody
// answered for a person off the project's list, and name the reply for one on it. So is the repeat of an attempt whose kept answer
// names the reply.
func TestNoAttemptNamesAReplyThatItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.Server.URL, Relay: true,
	}), nil)
	const asked = "session-that-a-hidden-one-replaces"
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, asked, apitest.SightSeen)
	listener.Replace(asked, f.HiddenSession)

	answers, reply := false, ""
	(*api.ServerAfterDeliveryCommitForTest(f.Rig.Served)) = func(ctx context.Context, write core.DeliveryWriteForTest) {
		if !answers {
			return
		}
		var attempt int
		if err := f.Rig.Database.Pool.QueryRow(ctx, `select max(attempt) from comment_deliveries where comment_id = $1`, write.PostID).Scan(&attempt); err != nil {
			t.Fatal(err)
		}
		testserver.AwaitAttemptSettled(t, f.Rig.Database, write.PostID, "", attempt)
		response := apitest.BearerRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/messages/"+write.PostID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": f.HiddenSession}, "attempt": attempt, "body": "It is this one."})
		if response.Code != http.StatusCreated {
			t.Fatalf("the hidden agent answers attempt %d: %d %s, want 201", attempt, response.Code, response.Body.String())
		}
		reply = apitest.DecodeBody[model.Message](t, response).ID
	}
	named := func(what string, response *httptest.ResponseRecorder, status int, reads bool) {
		t.Helper()
		var attempt struct {
			ReplyID    *string `json:"reply_id"`
			Deliveries []struct {
				ReplyID *string `json:"reply_id"`
			} `json:"deliveries"`
		}
		if response.Code != status || json.Unmarshal(response.Body.Bytes(), &attempt) != nil {
			t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
		}
		if len(attempt.Deliveries) == 1 {
			attempt.ReplyID = attempt.Deliveries[0].ReplyID
		}
		if got := attempt.ReplyID != nil && *attempt.ReplyID == reply; got != reads || !reads && strings.Contains(response.Body.String(), reply) {
			t.Errorf("%s names the reply %s: %t, want %t: %s", what, reply, got, reads, response.Body.String())
		}
	}
	send := func(login string) string {
		t.Helper()
		response := apitest.PostAgentMessage(t, f.Rig.Handler, asked, map[string]any{"body": "Which one is it?", "delivery": "steer"}, login)
		message := apitest.DecodeBody[model.Message](t, response)
		if answers {
			named("the send of "+login, response, http.StatusCreated, login == apitest.SightControl)
		}
		return message.ID
	}
	retry := func(login, message, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"}, login)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return f.Rig.Serve(request)
	}
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		answers = false
		unanswered := send(login)
		answers = true
		send(login)
		named("one more attempt of "+login, retry(login, unanswered, uuid.NewString()), http.StatusCreated, login == apitest.SightControl)
	}

	answers = false
	message, key := send(apitest.SightOutsider), uuid.NewString()
	answers = true
	turn := func(visibility string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), f.Rig.Database.Pool, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, visibility, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			t.Fatalf("make HIDDEN %s: %v", visibility, err)
		}
	}
	turn(model.ProjectPublic)
	kept := retry(apitest.SightOutsider, message, key)
	named("one more attempt while HIDDEN is public", kept, http.StatusCreated, true)
	turn(model.ProjectPrivate)
	repeated := retry(apitest.SightOutsider, message, key)
	named("its repeat once HIDDEN is private", repeated, http.StatusCreated, false)
	if want := strings.Replace(kept.Body.String(), `"`+reply+`"`, "null", 1); repeated.Body.String() != want {
		t.Errorf("the repeat answers %s, want the kept answer without its reply: %s", repeated.Body.String(), want)
	}
}

// TestNoDeliveryEventNamesAReplyThatItsReaderMayNotRead: an agent of HIDDEN replaces a visible agent
// and answers an attempt while the listener holds its send, so the relay records the event of an
// attempt that is answered already. The event of a direct post names no reply, for a person off the
// project's list and for one on it, and nothing in the log that the first one reads holds the reply's
// id. The control is the event of an issue's comment answered in the same way: it names its reply.
func TestNoDeliveryEventNamesAReplyThatItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	const asked = "session-that-a-hidden-one-replaces"
	listener := apitest.NewRoleRouteListener(t)
	var f *routedrives.SightFixture
	answered := make(chan *httptest.ResponseRecorder, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var post string
			if err := f.Rig.Database.Pool.QueryRow(r.Context(),
				`select comment_id::text from comment_deliveries where session_id = $1 and state = 'pending'`, asked).Scan(&post); err != nil {
				t.Errorf("read the post whose attempt is being sent: %v", err)
			} else {
				answered <- apitest.BearerRequest(t, f.Rig.Handler, http.MethodPost, "/api/v2/comments/"+post+"/replies", map[string]any{
					"actor": apitest.SessionActorOf(f.HiddenSession), "attempt": 1, "target": "session:" + asked, "body": "It is this one."})
			}
		}
		listener.Serve(w, r)
	}))
	testcleanup.Add(t, front.Close)
	f = routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: front.URL, EnvoyTimeout: apitest.PastAnyRun, Relay: true,
	}), nil)
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, asked, apitest.SightSeen)
	listener.Replace(asked, f.HiddenSession)

	type receipt struct {
		CommentID string  `json:"comment_id"`
		State     string  `json:"state"`
		ReplyID   *string `json:"reply_id"`
	}
	since := apitest.EventHead(t, f.Rig.Database)
	for _, row := range []struct {
		name, path string
		body       map[string]any
		direct     bool
	}{
		{"a direct post", "/api/v2/agents/" + asked + "/comments", map[string]any{"body": "Which one is it?", "delivery": "steer"}, true},
		{"a comment on an issue", "/api/v2/issues/" + f.Seen.Issue + "/comments", map[string]any{
			"body": "Which one is it?", "mentions": []map[string]any{{"target": "session:" + asked}}}, false},
	} {
		post := testserver.PostID(t, apitest.WantStatus(t, row.name,
			apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, row.path, row.body, apitest.SightOutsider), http.StatusCreated))
		reply := testserver.PostID(t, apitest.WantStatus(t, "the hidden agent's answer to "+row.name,
			testwait.Receive(t, "the hidden agent's answer to "+row.name, answered), http.StatusCreated))
		testserver.AwaitIntentsSettled(t, f.Rig.Database, post)
		var recorded string
		if err := f.Rig.Database.Pool.QueryRow(t.Context(),
			`select coalesce(reply_id::text, '') from comment_deliveries where comment_id = $1`, post).Scan(&recorded); err != nil || recorded != reply {
			t.Fatalf("the attempt of %s holds the reply %q (%v), want %s", row.name, recorded, err, reply)
		}
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
				path := fmt.Sprintf("%s?after=%d&limit=200", route, since)
				var log string
				event := testwait.Until(t, "the delivery event of "+row.name+" at "+path+" for "+login, func() (receipt, bool) {
					response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
					apitest.RequireTaken(t, path, response, http.StatusOK)
					log = response.Body.String()
					for _, item := range eventItems(t, path, response) {
						var event struct {
							Type    string          `json:"type"`
							Payload json.RawMessage `json:"payload"`
						}
						var read receipt
						if err := json.Unmarshal(item, &event); err != nil {
							t.Fatal(err)
						}
						if event.Type != model.CommentDeliveryEvent.Type() {
							continue
						}
						if err := json.Unmarshal(event.Payload, &read); err != nil {
							t.Fatal(err)
						}
						if read.CommentID == post {
							return read, true
						}
					}
					return receipt{}, false
				})
				if event.State != model.DeliveryStateSent {
					t.Errorf("%s gives %s the event of %s in state %s, want sent", path, login, row.name, event.State)
				}
				if names := event.ReplyID != nil && *event.ReplyID == reply; names == row.direct || row.direct && event.ReplyID != nil {
					t.Errorf("%s gives %s the event of %s, which names the reply: %t, want %t", path, login, row.name, names, !row.direct)
				}
				if row.direct && login == apitest.SightOutsider && strings.Contains(log, reply) {
					t.Errorf("%s gives %s the id of the reply %s that they may not read: %s", path, login, reply, log)
				}
			}
		}
	}
}
