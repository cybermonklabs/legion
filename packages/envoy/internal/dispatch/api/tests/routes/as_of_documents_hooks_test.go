//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAVersionThisBuildCannotReadIsReadAtACutAsItsBlocksAre(t *testing.T) {
	t.Parallel()
	_, handler, database, served := testserver.BrowserDocumentServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASDU", "Versions this build cannot read", "The spec.\n")
	const answerWord = "kestrel"
	newer := "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	versions := []struct {
		name, markdown string
		holdsAsk       bool
	}{
		{name: "plain", markdown: newer},
		{name: "planned", markdown: newer + "\n:::plan_task{#t1}\nRead the version.\n:::\n"},
		{name: "asked", holdsAsk: true, markdown: newer + "\n" +
			`:::ask{#count urgency="low" multiple="false" state="answered" answered_by="alice" selected="[&#x22;Heron&#x22;]" answer="The ` +
			answerWord + ` count."}` + "\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"},
	}
	documents := make([]model.Artifact, len(versions))
	for index, version := range versions {
		documents[index] = apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, version.name+".md", "Before.\n").Artifact
	}
	testserver.SettleServed(t, served)
	for index, version := range versions {
		written, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1`,
			documents[index].ID, version.markdown)
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("store the %s version a newer build wrote: %v, %d rows; want one", version.name, err, written.RowsAffected())
		}
	}
	cut := apitest.DatabaseCut(t, database)

	for index, version := range versions {
		for _, query := range []string{"", "?blocks=true"} {
			for _, readsAsks := range []bool{false, true} {
				target := testserver.WithAsOf(t, "/api/v1/artifacts/"+documents[index].ID+"/text"+query, cut)
				response := apitest.TextRead(t, handler, target, readsAsks)
				what := fmt.Sprintf("GET %s (the %s version, Dispatch-Asks %t)", target, version.name, readsAsks)
				if version.holdsAsk || query != "" {
					var refusal apitest.RefusalAnswer
					_ = json.Unmarshal(response.Body.Bytes(), &refusal)
					if response.Code != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
						t.Errorf("%s answers %d %s, want 409 DOC_NEWER_CONTENT", what, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()))
					}
					if strings.Contains(response.Body.String(), answerWord) {
						t.Errorf("%s shows %q, a word of the answer the stored version holds: %s", what, answerWord, response.Body.String())
					}
					continue
				}
				var text documentkit.ArtifactTextForTest
				if err := json.Unmarshal(response.Body.Bytes(), &text); response.Code != http.StatusOK || err != nil {
					t.Errorf("%s answers %d %s (%v), want 200 with the stored markdown", what, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()), err)
					continue
				}
				if text.Markdown != version.markdown {
					t.Errorf("%s serves the markdown %q, want the stored %q", what, text.Markdown, version.markdown)
				}
			}
		}
	}
}
