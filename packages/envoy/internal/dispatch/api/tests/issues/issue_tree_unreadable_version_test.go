//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestAnIssueTreeOverAVersionThisBuildCannotReadAnswers409(t *testing.T) {
	t.Parallel()
	for _, unread := range []struct{ name, markdown, code, names string }{
		{"an element of a newer build", apitest.DeclaredNewerElement, "DOC_NEWER_CONTENT", docs.UnknownElementForTest},
		{"block HTML", "\n<div>\nOutside the schema.\n</div>\n", "DOC_SCHEMA", "HTML"},
	} {
		t.Run(unread.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			issue := apitest.CreateInteractionIssue(t, handler, "TRUR", "A tree over "+unread.name,
				":::requirement{#noted}\nRead the note[^old].\n:::\n\n"+
					"> :::requirement{#quoted}\n> A **quoted** requirement.\n> :::\n\n"+
					"[^old]: The old definition.\n")
			var holder string
			if err := database.Pool.QueryRow(t.Context(), `
				select parent_block_id from document_blocks where artifact_id=$1::uuid and block_id='quoted'`,
				issue.PrimaryArtifactID).Scan(&holder); err != nil || holder == "" {
				t.Fatalf("read the quoted requirement's indexed container: %q (%v)", holder, err)
			}
			apitest.SeedExec(t, database, "store a container revision that leaves the quoted block's place open", `
				insert into document_block_texts (artifact_id,block_id,version,text) values ($1::uuid,$2,2,$3)`,
				issue.PrimaryArtifactID, holder, "````\n  "+apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, "quoted")+"\n````")
			tree := "/api/v2/issues/" + issue.Key + "/tree"
			reads := []struct{ name, target string }{
				{"a block that calls a footnote", tree},
				{"a block whose place is open", tree + "?" + url.Values{
					"branch": {apitest.QmArtifactRefKey(t, database, issue.PrimaryArtifactID) + "#" + holder},
				}.Encode()},
			}
			for _, read := range reads {
				apitest.TreesRequest(t, handler, read.target, true)
			}
			apitest.SeedExec(t, database, "store "+unread.name+" in the tree's indexed revision", `
				update artifact_versions set markdown=$2 where artifact_id=$1::uuid and number=1`,
				issue.PrimaryArtifactID, apitest.VersionText(t, database, issue.PrimaryArtifactID, 1)+unread.markdown)
			for _, read := range reads {
				for _, trees := range []bool{false, true} {
					request := httptest.NewRequest(http.MethodGet, read.target, nil)
					request.Header.Set("X-Dispatch-User", "alice")
					if trees {
						request.Header.Set("Dispatch-Trees", "1")
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					name := fmt.Sprintf("%s, trees=%v", read.name, trees)
					t.Run(name, func(t *testing.T) {
						apitest.RequireRefusedNaming(t, name, response, http.StatusConflict, unread.code, unread.names)
					})
				}
			}
		})
	}
}
