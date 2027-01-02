package workflowstore

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWorkflowNoticesListCarriedAndNewCommentsOnce holds each owed attempt to one comment notice,
// including a message carried by the bridge. Restoring the message arm duplicates the carried
// notice; omitting either terminal mark lists an accepted or withdrawn attempt as still owed.
func TestWorkflowNoticesListCarriedAndNewCommentsOnce(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const issue, session = "LEG-1", "notice-session"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	var event int64
	if err := pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, 1, 'notice.test', '{"kind":"system","id":"dispatch-task-workflow"}', '{}', false)
		returning id`, issue).Scan(&event); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, mark string
		carried    bool
		owed       bool
	}{
		{"carried pending", "", true, true},
		{"new pending", "", false, true},
		{"carried withdrawn", "withdrawn_at", true, false},
		{"carried accepted", "accepted_at", true, false},
		{"new withdrawn", "withdrawn_at", false, false},
		{"new accepted", "accepted_at", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, kind := uuid.NewString(), "comment"
			if row.carried {
				kind = "message"
				if _, err := pool.Exec(ctx, `
					insert into messages (id, issue_key, author, body, target)
					values ($1, $2, '{"kind":"system","id":"dispatch-task-workflow"}', 'An old notice.', $3)`,
					id, issue, "session:"+session); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state)
					values ($1, 1, 'aside', $2, 'pending')`, id, session); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := pool.Exec(ctx, `
					insert into comments (id, issue_key, author, body)
					values ($1, $2, '{"kind":"system","id":"dispatch-task-workflow"}', 'A new notice.')`, id, issue); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, $2, 1, 'aside', $3, 'pending')`, id, "session:"+session, session); err != nil {
					t.Fatal(err)
				}
			}
			if row.mark != "" {
				mark := row.mark + " = now()"
				if row.mark == "accepted_at" {
					mark += ", accepted_as = 'user_turn'"
				}
				if _, err := pool.Exec(ctx, `update comment_deliveries set `+mark+` where comment_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := pool.Exec(ctx, `
				insert into delivery_intents
				(post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, claimed_at)
				values ($1, $2, $3, 1, $4, $5, 1, $6, 'direct', 'aside', $7, now())`,
				kind, id, "session:"+session, event, "issue:"+issue, session, id); err != nil {
				t.Fatal(err)
			}
			notices, err := workflowNoticesOf(ctx, pool, issue)
			if err != nil {
				t.Fatal(err)
			}
			var found []WorkflowNotice
			for _, notice := range notices {
				if notice.ID == id {
					found = append(found, notice)
				}
			}
			if !row.owed {
				if len(found) != 0 {
					t.Fatalf("an attempt marked %s is still owed: %+v", row.mark, found)
				}
				return
			}
			if len(found) != 1 {
				t.Fatalf("one owed attempt has %d notices: %+v", len(found), found)
			}
			notice := found[0]
			if notice.Kind != "comment" || notice.SourceID != id || notice.Recipient != "session:"+session ||
				notice.Attempt != 1 || notice.SourceEvent == nil || *notice.SourceEvent != event ||
				notice.Sequence == nil || *notice.Sequence != 1 || notice.intentAddressee != session {
				t.Errorf("the owed comment lost its attempt or original intent: %+v", notice)
			}
		})
	}
}
