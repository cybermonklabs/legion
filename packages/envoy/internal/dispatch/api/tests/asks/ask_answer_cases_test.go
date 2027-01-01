//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/answercases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestTheRepliesReadShowsTheSharedAnswerCases(t *testing.T) {
	t.Parallel()
	cases := answercases.Read(t, "../../../model/testdata/cases/ask-answer-lines.json")
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer lines", "A spec")
	requireLine := func(name, askID, how, want string) {
		t.Helper()
		row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), askID)
		if row.Reply.Kind != "answer" || row.Reply.Author != (model.Actor{Kind: "user", ID: "bob"}) || row.Reply.FirstLine != want {
			t.Errorf("%s: the reply of alice's row, %s, = %s by %+v reading %q; want bob's answer reading %q", name, how, row.Reply.Kind, row.Reply.Author, row.Reply.FirstLine, want)
		}
	}
	for _, c := range cases {
		selected, written := c.Labels, c.Written
		options := make([]map[string]string, len(selected))
		for index, label := range selected {
			options[index] = map[string]string{"label": label}
		}
		asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which transport, for " + c.Name + "?", "options": options, "multiple": true,
		}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("%s: alice's ask: status=%d body=%s", c.Name, asked.Code, asked.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, asked)
		want, _ := refs.FirstLine(c.Line, apitest.TestOrigins)

		answer := map[string]any{"state": "answered", "expected_edited_at": nil, "selected": selected, "text": written}
		if c.Line == "" {
			answer = map[string]any{"state": "answered", "expected_edited_at": nil, "text": "A stand-in."}
		}
		answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", answer, "bob")
		if answered.Code != http.StatusOK {
			t.Fatalf("%s: bob's answer: status=%d body=%s", c.Name, answered.Code, answered.Body.String())
		}
		if c.Line != "" {
			requireLine(c.Name, ask.ID, "as the ask's node holds it", want)
		}

		taken, err := database.Pool.Exec(context.Background(), `
			update asks set node_kind = null, node_address = null,
			       answer = answer || jsonb_build_object('selected', $2::text::jsonb, 'text', $3::text::jsonb)
			 where id = $1::uuid and node_kind is not null
		`, ask.ID, string(c.Selected), string(c.Text))
		if err != nil || taken.RowsAffected() != 1 {
			t.Fatalf("%s: hold the answer on the ask's row alone: %d rows (%v), want the one row, which named its node", c.Name, taken.RowsAffected(), err)
		}
		requireLine(c.Name, ask.ID, "as the ask's row alone holds it", want)
	}
}
