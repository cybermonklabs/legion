//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

// The code in the quote writes the quoted block's lines behind a list marker, so the quote alone
// does not say where the block stands, and its tree is read from the whole version.
func TestAnIssueTreeWithTreesOverAVersionThisBuildCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	const spec = ":::requirement{#noted}\nRead the note[^old].\n:::\n\n" +
		"> ```\n> - :::requirement{#quoted}\n> A **quoted** requirement.\n> :::\n> ```\n>\n" +
		"> :::requirement{#quoted}\n> A **quoted** requirement.\n> :::\n\n" +
		"[^old]: The old definition.\n"
	for _, unread := range []struct {
		name, markdown string
		status         int
		code, names    string
	}{
		{"an element of a newer build", apitest.DeclaredNewerElement, http.StatusConflict, "DOC_NEWER_CONTENT", docs.UnknownElementForTest},
		{"block HTML", "\n<div>\nOutside the schema.\n</div>\n", http.StatusConflict, "DOC_SCHEMA", "HTML"},
		{"a block pointer that breaks a rule", "\n:::plan_task{#broken serves=\"bad\"}\nA task.\n:::\n", http.StatusBadRequest, "INVALID_MARKDOWN", "serves"},
	} {
		t.Run(unread.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			issue := apitest.CreateInteractionIssue(t, handler, "TRUR", "A tree over "+unread.name, spec)
			var quote string
			if err := database.Pool.QueryRow(t.Context(), `
				select parent_block_id from document_blocks where artifact_id=$1::uuid and block_id='quoted'`,
				issue.PrimaryArtifactID).Scan(&quote); err != nil || quote == "" {
				t.Fatalf("read the quote that holds the requirement: %q (%v)", quote, err)
			}
			tree := "/api/v2/issues/" + issue.Key + "/tree"
			reads := []struct{ name, target string }{
				{"a block that calls a footnote", tree},
				{"a block whose quote holds its lines twice", tree + "?" + url.Values{
					"branch": {apitest.QmArtifactRefKey(t, database, issue.PrimaryArtifactID) + "#" + quote},
				}.Encode()},
			}
			for _, read := range reads {
				apitest.TreesRequest(t, handler, read.target, true)
			}
			apitest.SeedExec(t, database, "store "+unread.name+" in the tree's indexed revision", `
				update artifact_versions set markdown=$2 where artifact_id=$1::uuid and number=1`,
				issue.PrimaryArtifactID, apitest.VersionText(t, database, issue.PrimaryArtifactID, 1)+unread.markdown)
			for _, read := range reads {
				t.Run(read.name, func(t *testing.T) {
					apitest.TreesRequest(t, handler, read.target, false)
					request := httptest.NewRequest(http.MethodGet, read.target, nil)
					request.Header.Set("X-Dispatch-User", "alice")
					request.Header.Set("Dispatch-Trees", "1")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					apitest.RequireRefusedNaming(t, read.name, response, unread.status, unread.code, unread.names)
				})
			}
		})
	}
}
