//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestABlockReplysDeleteEventNamesTheBlockItAnswersAndNoTextOfIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A block reply's delete event", "A spec")
	parent := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The standing parent.\n\nIts second paragraph."}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "a block reply to withdraw", "in_reply_to": parent.ID, "in_reply_to_block": "b1",
	}, "bob")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The standing comment."}, "alice")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "a comment reply to withdraw", "reply_to": root.ID, "reply_to_block": "b1",
	}, "bob")

	apitest.DeleteIssueMessage(t, handler, message.ID, "bob")
	apitest.DeleteThreadComment(t, handler, comment.ID, "bob")

	events := decodedIssueEvents(t, handler, issue.Key)
	for _, reply := range []struct {
		id, created, deleted string
		routing              []string
	}{
		{id: message.ID, created: "message.answered", deleted: "message.deleted", routing: []string{"in_reply_to"}},
		{id: comment.ID, created: "comment.created", deleted: "comment.deleted", routing: []string{"reply_to", "thread_root_id"}},
	} {
		var created, deleted map[string]any
		for _, event := range events {
			if event.Payload["id"] != reply.id {
				continue
			}
			switch event.Type {
			case reply.created:
				created = event.Payload
			case reply.deleted:
				deleted = event.Payload
			}
		}
		if created == nil || deleted == nil {
			t.Fatalf("the log holds %s %v and %s %v of reply %s, want both", reply.created, created, reply.deleted, deleted, reply.id)
		}
		block, _ := deleted["reply_block"].(map[string]any)
		if block == nil {
			t.Fatalf("the %s of reply %s carries reply_block %v, want the block it names", reply.deleted, reply.id, deleted["reply_block"])
		}
		if node, _ := block["node"].(string); node == "" {
			t.Fatalf("the %s of reply %s carries reply_block.node %v, want the node of the block it names", reply.deleted, reply.id, block["node"])
		}
		if block["block_id"] != "b1" {
			t.Fatalf("the %s of reply %s carries reply_block.block_id %v, want b1", reply.deleted, reply.id, block["block_id"])
		}
		if text, present := block["text"]; !present || text != "" {
			t.Fatalf("the %s of reply %s carries reply_block.text %v (present %t), want \"\"", reply.deleted, reply.id, text, present)
		}
		for _, field := range reply.routing {
			if value, _ := created[field].(string); value == "" {
				t.Fatalf("the %s of reply %s carries %s %v, so its delete event proves nothing", reply.created, reply.id, field, created[field])
			}
			if deleted[field] != created[field] {
				t.Fatalf("the %s of reply %s carries %s %v, want %v as its creation carried it", reply.deleted, reply.id, field, deleted[field], created[field])
			}
		}
		if reply.deleted == "message.deleted" {
			if preview, _ := deleted["reply_body"].(string); preview != "" {
				t.Fatalf("the message.deleted of reply %s carries reply_body %q, want none", reply.id, preview)
			}
		}
	}
}
