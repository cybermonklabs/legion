//go:build testhooks

package rest_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

func TestTheDeleteMarkHookSendsOneSignalForItsMark(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	var marked string
	if !t.Run("the marks", func(t *testing.T) {
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, Rooms: rooms})
		issue := apitest.CreateArtifactIssue(t, handler)
		marked = testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n").ID
		for _, action := range []string{"clear", "mark", "mark", "clear"} {
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+marked+"/_test/delete-mark",
				map[string]string{"action": action}, "alice"); response.Code != http.StatusNoContent {
				t.Fatalf("%s answered %d %s, want 204", action, response.Code, response.Body.String())
			}
		}
	}) {
		return
	}

	var got []string
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeRemoved {
			got = append(got, signal.Room)
		}
	}
	if want := []string{marked}; !slices.Equal(got, want) {
		t.Errorf("the bus named the removed documents %v, want %v", got, want)
	}
}
