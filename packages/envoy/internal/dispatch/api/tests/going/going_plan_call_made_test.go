//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestTheUndoOfAMadeCommentKeepsItOnceSomebodyWroteInIt(t *testing.T) {
	t.Parallel()
	const words = "The ferry leaves from the north pier."
	for _, tc := range []struct{ name, later string }{
		{"new_words", "The ferry leaves from the south pier now."},
		{"the_same_words_again", words},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := startCommandCall(t, words)
			if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
				t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
			}
			landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil {
				t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
			}
			comment := landings[0].Effect.Item
			if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
				t.Fatal(err)
			}
			apitest.RequireCommandStatus(t, "Alice edits the comment the run made", apitest.DispatchRequest(t, c.W.Alice, http.MethodPatch,
				"/api/v2/comments/"+comment, map[string]any{"body": tc.later}, ""), http.StatusOK)
			res := apitest.ReverseCommand(c.W.Alice, c.Path)
			apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
			outcome := apitest.DecodeBody[goingplan.Undo](t, res)
			kept := apiMoveGoing.KeptGoingFieldForTest("", nil).Message
			if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 {
				t.Fatalf("the Undo answered %s, want the comment's one line", res.Body)
			}
			for _, field := range outcome.Lines[0].Fields {
				if field.OK || field.Message != kept {
					t.Fatalf("the Undo of a comment edited after the run answered %+v, want it kept: %q", field, kept)
				}
			}
			var deleted bool
			var body string
			if err := c.W.Db.Pool.QueryRow(t.Context(), `select deleted_at is not null, body from comments where id = $1::uuid`,
				comment).Scan(&deleted, &body); err != nil || deleted || body != tc.later {
				t.Fatalf("the Undo deleted the comment Alice edited after the run (deleted %t, body %q, %v), want it kept with her words", deleted, body, err)
			}
		})
	}
}
