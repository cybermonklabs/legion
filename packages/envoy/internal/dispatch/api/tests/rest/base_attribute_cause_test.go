//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEveryBaseAttributeTupleCarriesTheWriteThatCausedIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A paragraph of the spec.\n")
	const writer = "019a1c0b-3333-7000-8000-000000000003"

	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{
			"body":  "A comment whose every stated fact names the write that stored it.",
			"actor": map[string]string{"kind": "session", "id": writer},
		}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	written := apitest.DecodeBody[model.Comment](t, response)
	event := apitest.CommentCreatedEvent(t, database, written.ID)

	rows, err := database.Pool.Query(ctx, `
		select kind, to_kind, to_id, source_event
		from graph_tuples
		where from_kind = 'comment' and from_id = $1
		order by seq
	`, written.ID)
	if err != nil {
		t.Fatalf("read the tuples the write appended: %v", err)
	}
	defer rows.Close()
	values := map[string]string{}
	appended := 0
	for rows.Next() {
		var kind, toKind, toID string
		var cause int64
		if err := rows.Scan(&kind, &toKind, &toID, &cause); err != nil {
			t.Fatalf("read the tuples the write appended: %v", err)
		}
		appended++
		if cause != event {
			t.Errorf("the %s tuple (%s %q) carries cause %d, want the event %d the same transaction appended",
				kind, toKind, toID, cause, event)
		}
		if toKind == graphstore.KindValue {
			values[kind] = toID
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tuples the write appended: %v", err)
	}
	if appended == 0 {
		t.Fatal("the comment create path appended no tuple at all")
	}

	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, "comment", written.ID)
	if err != nil || !held {
		t.Fatalf("read the comment's node: held=%t err=%v", held, err)
	}
	for attribute, row := range map[string]string{
		"visibility": node.Visibility,
		"state":      node.State,
	} {
		stated, ok := values[attribute]
		if !ok {
			t.Errorf("the write appended no %s tuple, while the node row reads %q", attribute, row)
			continue
		}
		if stated != row {
			t.Errorf("the %s tuple states %q and the node row reads %q", attribute, stated, row)
		}
	}
}
