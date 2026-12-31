//go:build testhooks

package conversations_test

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheAuthorOfAnOlderErrorTextLeavesTheCommentListUnchanged: a reader that holds the list from before the key fill is
// told that nothing changed. The control has the trigger function from before the fill's step, and the fill refuses to run.
func TestTheAuthorOfAnOlderErrorTextLeavesTheCommentListUnchanged(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		name    string
		earlier bool
	}{{"the fill", false}, {"control: the earlier function", true}} {
		t.Run(mark.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateInteractionIssue(t, handler, "OLDERR", "An older error text", "A spec")
			comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment that an agent could not take.")
			apitest.SeedExec(t, database, "the failed delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
				values ($1, 'session:ses_older', 1, 'steer', 'ses_older', 'failed', 'No active model on session')`, comment.ID)
			apitest.SeedExec(t, database, "its receipt", `with bumped as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, last_seq, 'comment.delivery', '{"kind":"session","id":"ses_older"}', jsonb_build_object('comment_id', $2::text,
					'target', 'session:ses_older', 'attempt', 1, 'state', 'failed', 'error', 'No active model on session'), false from bumped`, issue.Key, comment.ID)
			if mark.earlier {
				function, err := store.RowSecurityErrorAuthorMarkDownSQL()
				if err != nil {
					t.Fatal(err)
				}
				apitest.SeedExec(t, database, "the earlier function", function)
			}
			target := apitest.CommentListOf(issue.Key)
			held := testserver.CommentListValidator(t, handler, target, "GET "+target)

			err := database.FillKeys(t.Context(), slog.New(slog.DiscardHandler))
			if mark.earlier {
				if !errors.Is(err, store.ErrKeyFillStrayed) || !strings.Contains(err.Error(), "comment_list_marks") {
					t.Errorf("the fill answers %v, want its refusal to change comment_list_marks", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if named := apitest.CountRows(t, database, `select count(*) from comment_deliveries where comment_id = $1 and error_author ->> 'id' = 'ses_older'`, comment.ID); named != 1 {
				t.Fatalf("the fill named the author of %d error texts, want 1", named)
			}
			if again := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: held}); again.Code != http.StatusNotModified {
				t.Errorf("after the fill the comment list answers %d to its earlier ETag, want 304", again.Code)
			}
		})
	}
}
