//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func TestClearingADeleteMarkRestoresTheRecordedRoomHead(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
			issue := apitest.CreateArtifactIssue(t, handler)
			const markdown = "# Notes\n\nA line.\n"
			document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", markdown)
			before, err := docs.ReadRoomHead(ctx, database.Pool, document.ID)
			if err != nil || !before.Recorded || before.Removed || before.Head == 0 {
				t.Fatalf("the new document's room head is %+v, %v, want its recorded live history", before, err)
			}
			path := "/api/v1/artifacts/" + document.ID + "/_test/delete-mark"
			if version == "v2" {
				path = core.TestHookV2PatternForTest(path)
			}
			for _, action := range []string{"mark", "clear"} {
				if action == "clear" {
					marked := apitest.ReadDeleteMark(t, database, document.ID)
					refused := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": "restore"}, "alice")
					if refused.Code != http.StatusBadRequest {
						t.Fatalf("an unknown action answered %d %s, want 400", refused.Code, refused.Body.String())
					}
					if code, _ := testserver.RefusalOf(t, refused); code != "INVALID_BODY" {
						t.Fatalf("an unknown action was refused with %s, want INVALID_BODY", code)
					}
					if head, err := docs.ReadRoomHead(ctx, database.Pool, document.ID); err != nil || !head.Removed {
						t.Fatalf("after the refused action the room head is %+v, %v, want still removed", head, err)
					}
					if got := apitest.ReadDeleteMark(t, database, document.ID); got != marked {
						t.Fatalf("the refused action left delete mark %+v, want %+v unchanged", got, marked)
					}
				}
				answer := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice")
				if answer.Code != http.StatusNoContent {
					t.Fatalf("%s answered %d %s, want 204", action, answer.Code, answer.Body.String())
				}
				head, err := docs.ReadRoomHead(ctx, database.Pool, document.ID)
				if err != nil {
					t.Fatalf("read the room head after %s: %v", action, err)
				}
				if action == "mark" {
					if !head.Removed {
						t.Fatalf("after mark the room head is %+v, want removed", head)
					}
				} else if head != before {
					t.Fatalf("after clear the room head is %+v, want the original live head %+v", head, before)
				}
			}
			var removed, removalTimeCleared, sameTransaction bool
			if err := database.Pool.QueryRow(ctx, `
				select s.removed, s.removed_at is null, s.xmin = d.xmin
				from doc_room_state s join artifact_deletions d using (artifact_id)
				where s.artifact_id = $1`, document.ID).Scan(&removed, &removalTimeCleared, &sameTransaction); err != nil {
				t.Fatalf("read the cleared removal fields and their transaction: %v", err)
			}
			if removed || !removalTimeCleared || !sameTransaction {
				t.Fatalf("clear left removed %t, removal time cleared %t, same transaction %t, want false, true, true",
					removed, removalTimeCleared, sameTransaction)
			}
			cleared := apitest.ReadDeleteMark(t, database, document.ID)
			if !cleared.Held || cleared.DeletedAt != "" || cleared.DeletedBy != "" || cleared.Count != 1 {
				t.Fatalf("clear left delete mark %+v, want no mark and the retained count 1", cleared)
			}
			text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
			if text.Code != http.StatusOK {
				t.Fatalf("read the cleared document: %d %s, want 200", text.Code, text.Body.String())
			}
			if got := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, text).Markdown; got != markdown {
				t.Fatalf("the cleared document reads %q, want %q", got, markdown)
			}
		})
	}
}
