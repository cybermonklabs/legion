//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs the process-wide block schema after search snippets are drawn.
func TestSearchRetriesSnippetsAndFinalDisplayTogether(t *testing.T) {
	for _, moves := range []int{0, 1, 2} {
		t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateInteractionIssue(t, handler, "SRCHSCHEMA", "Search schema fixture", "Spec.\n")
			apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": ":::callout{#c}\nZqschemafind appears here.\n:::\n"}, "alice")
			target := "/api/v1/search/results?q=Zqschemafind&keywords_only=true&kind=comment"
			before := apitest.SchemaPageRequest(t, handler, target)
			if before.Code != http.StatusOK || !bytes.Contains(before.Body.Bytes(), []byte(`"snippet_tree"`)) {
				t.Fatalf("search fixture: %d %s", before.Code, before.Body.Bytes())
			}
			reads := 0
			(*api.ServerBeforeSearchAskStatesForTest(served)) = func(_ context.Context) error {
				reads++
				if reads <= moves {
					since := 1
					if reads == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					return pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since))
				}
				return nil
			}
			response := apitest.SchemaPageRequest(t, handler, target)
			(*api.ServerBeforeSearchAskStatesForTest(served)) = nil
			wantReads := 1
			if moves != 0 {
				wantReads = 2
			}
			if reads != wantReads {
				t.Fatalf("search display prepared %d times, want %d", reads, wantReads)
			}
			if moves == 2 {
				if response.Code != http.StatusServiceUnavailable || bytes.Contains(response.Body.Bytes(), []byte(`"results"`)) {
					t.Fatalf("two moves: %d %s, want refusal without search results", response.Code, response.Body.Bytes())
				}
				return
			}
			stable := apitest.SchemaPageRequest(t, handler, target)
			got := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			want := apitest.DecodeBody[displaymodel.SearchResponse](t, stable)
			if len(got.Results) != 1 || len(want.Results) != 1 || got.Results[0].Snippet != want.Results[0].Snippet || !bytes.Equal(got.Results[0].SnippetTree, want.Results[0].SnippetTree) {
				t.Fatalf("search retains an overtaken snippet: got %+v; stable %+v", got.Results, want.Results)
			}
			old := apitest.DecodeBody[displaymodel.SearchResponse](t, before)
			if moves == 1 && bytes.Equal(old.Results[0].SnippetTree, want.Results[0].SnippetTree) {
				t.Fatal("negative control: the installed schema does not change this snippet fixture")
			}
		})
	}
}
