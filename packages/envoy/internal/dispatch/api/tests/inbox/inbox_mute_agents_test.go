//go:build testhooks

package inbox_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func muteAgentItem(t *testing.T, seed apitest.InboxReadSeed, login, root string) map[string]any {
	t.Helper()
	item := testserver.DismissItemsV2(t, seed.Database, login, apitest.MarkedV2{Kind: "message", ID: root})[0]
	delete(item, "dismissed")
	item["muted"] = true
	return item
}

func TestAMutedAgentConversationStaysOutAndReadWhileItsAgentReplies(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler := seed.Handler
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{"items": []map[string]any{muteAgentItem(t, seed, "alice", seed.Agent)}}, 1)
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{"items": []map[string]any{muteAgentItem(t, seed, "alice", seed.Agent)}}, 0)

	for round := 1; round <= 3; round++ {
		replied := apitest.ReplyTo(t, handler, seed.Agent, fmt.Sprintf("Update %d.", round))
		if replied.Code != http.StatusCreated {
			t.Fatalf("round %d: the agent's reply: %d %s", round, replied.Code, replied.Body.String())
		}
		reply := apitest.DecodeBody[model.Message](t, replied).ID
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			dismissed := apitest.ThreadRowsOf(t, handler, route, apiinbox.MyRepliesStateDismissedForTest)
			index := slices.IndexFunc(dismissed, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == seed.Agent })
			if index < 0 {
				t.Fatalf("%s round %d: no Dismissed row for the Agent conversation %s", route, round, seed.Agent)
			}
			if row := dismissed[index]; !apitest.Muted(row.Muted) || row.DismissedAt == nil || row.Unread || row.UnreadCount != 0 || row.Reply.ID != reply {
				t.Fatalf("%s round %d: %+v, want muted, dismissed and read at the agent's reply %s", route, round, row, reply)
			}
			for _, state := range []string{apiinbox.MyRepliesStateInboxForTest, apiinbox.MyRepliesStateUnreadForTest} {
				for _, row := range apitest.ThreadRowsOf(t, handler, route, state) {
					if row.ThreadID == seed.Agent {
						t.Fatalf("%s round %d: %s holds the muted Agent conversation", route, round, state)
					}
				}
			}
		}
		inbox := readUnifiedInboxAs(t, handler, "alice", "")
		for _, row := range inbox.Items {
			if row.Thread != nil && row.Thread.ThreadID == seed.Agent {
				t.Fatalf("round %d: the unified Inbox shows the muted Agent conversation", round)
			}
		}
		for _, count := range []int{inbox.Counts.ThreadsUnread, readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread} {
			if count != before-1 {
				t.Fatalf("round %d: the unified Inbox counts %d unread, want %d", round, count, before-1)
			}
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/message/"+seed.Agent, nil, "alice")
		if mark := apitest.DecodeBody[apiinbox.MarkV2](t, response); response.Code != http.StatusOK || !apitest.Muted(mark.Muted) || mark.Dismissed == nil || !*mark.Dismissed {
			t.Fatalf("round %d: mark message/%s: %d %s, want muted and dismissed", round, seed.Agent, response.Code, response.Body.String())
		}
	}
}
