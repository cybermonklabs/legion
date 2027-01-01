//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPersonsOwnAgentReplyWaitsAtTheRootWhileAnOlderReplyHoldsItForKeyShare(t *testing.T) {
	t.Parallel()
	f := testserver.NewOwnDismissFixture(t)
	response := apitest.PostAgentMessage(t, f.Handler, "s1", map[string]any{"body": "Is the canary green?", "delivery": "btw"}, "alice")
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	root := apitest.DecodeBody[model.Message](t, response)
	held := apitest.BeginGateHold(t, f.Database, "the session's first reply, before commit")
	older := testserver.WriteAgentReply(t, held.Tx, root.ID, "session", "s1", testserver.DatabaseNow(t, held.Tx))

	replied := apitest.StartOwnAgentReply(t, f.Handler, root.ID)
	storetest.WaitForStatementBehind(t, f.Database, held.Tx, conversationkit.OwnAgentReplyLockRootForTest)
	held.Commit(t)

	response = testwait.Receive(t, "the own reply to answer", replied)
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	testserver.RequireOwnReplyKeeps(t, f, apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true})
	var read bool
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from user_agent_reply_read where login = 'alice' and session_id = 's1' and reply_id = $1)
	`, older).Scan(&read); err != nil || !read {
		t.Errorf("the session reply that committed while alice waited was marked read = %t (err %v), want true", read, err)
	}
}

func TestAPersonsOwnAgentReplyLocksTheBlockParentBeforeTheRoot(t *testing.T) {
	t.Parallel()
	f := testserver.NewOwnDismissFixture(t)
	response := apitest.PostAgentMessage(t, f.Handler, "s1", map[string]any{"body": "Is the canary green?", "delivery": "btw"}, "alice")
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	root := apitest.DecodeBody[model.Message](t, response)
	const paragraph = "Is it green on both hosts?"
	response = apitest.PostAgentMessage(t, f.Handler, "s1", map[string]any{
		"body": paragraph, "delivery": "btw", "in_reply_to": root.ID,
	}, "alice")
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	parent := apitest.DecodeBody[model.Message](t, response)

	const parentLock = `select 1 from messages where id = $1 for no key update`
	held := apitest.HoldGateRow(t, f.Database, "the nested block parent", parentLock, parent.ID)
	replied := apitest.StartOwnAgentReplyOn(t, f.Handler, parent.ID, "b1")
	storetest.WaitForStatementBehind(t, f.Database, held.Tx, parentLock)

	testserver.WriteAgentReply(t, held.Tx, parent.ID, "session", "s1", testserver.DatabaseNow(t, held.Tx))
	held.Commit(t)

	response = testwait.Receive(t, "the own block reply to answer", replied)
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	written := apitest.DecodeBody[model.Message](t, response)
	apitest.RequireReplyBlock(t, "the own reply", written.ReplyBlock, &model.ReplyBlock{
		Node: "message/" + parent.ID + "#b1", BlockID: "b1", Text: paragraph,
	})
	testserver.RequireOwnReplyKeeps(t, f, apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true})
}
