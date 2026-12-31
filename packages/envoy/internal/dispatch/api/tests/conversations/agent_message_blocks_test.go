//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestAMessageToAnAgentAndABroadcastIndexTheirBlockAndNoLinkOfIt(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "The list opens on its first page.\n")
	block := testserver.BlockIDsByText(t, handler, notes.ID)["The list opens on its first page."]
	cited := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, block)
	for _, path := range []string{"/api/v1/agents/planner/messages", "/api/v2/agents/planner/messages", "/api/v1/broadcasts", "/api/v2/broadcasts"} {
		text := "Sent by " + path + ": read " + cited + "."
		input := map[string]any{"body": text, "delivery": "steer"}
		if strings.HasSuffix(path, "/broadcasts") {
			input["session_ids"] = []string{"planner"}
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		if response.Code < 200 || response.Code > 299 {
			t.Errorf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
			continue
		}
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from messages where body = $1`, text).Scan(&id); err != nil {
			t.Fatalf("read the message that %s stored: %v", path, err)
		}
		if got, want := apitest.MessageBlockLayout(t, database, id), "b1:paragraph:"+text; got != want {
			t.Errorf("the message of %s holds the blocks %q, want %q", path, got, want)
		}
		if links := apitest.ItemBlockRefs(t, database, "message", id); len(links) != 0 {
			t.Errorf("the message of %s links %v, want none: a message in an agent's conversation is cited by no list", path, links)
		}
	}
}
