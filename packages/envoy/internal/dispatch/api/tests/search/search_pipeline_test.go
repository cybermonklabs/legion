//go:build testhooks

package search_test

import (
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var searchPipelineBase = api.SearchPipelineInputsForTest{
	BuildCommit:         "0123456789abcdef0123456789abcdef01234567",
	EmbedderIdentity:    embed.BedrockModel,
	EmbeddedTextVersion: refs.EmbeddedTextVersion,
}

var searchPipelineChanges = map[string]func(*api.SearchPipelineInputsForTest){
	"BuildCommit": func(inputs *api.SearchPipelineInputsForTest) {
		inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98"
	},
	"EmbedderIdentity": func(inputs *api.SearchPipelineInputsForTest) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbeddedTextVersion": func(inputs *api.SearchPipelineInputsForTest) {
		inputs.EmbeddedTextVersion = refs.EmbeddedTextVersion + 1
	},
}

func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	for name, change := range searchPipelineChanges {
		changed := searchPipelineBase
		change(&changed)
		if api.SearchPipelineVersionForTest(changed) == api.SearchPipelineVersionForTest(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, api.SearchPipelineVersionForTest(searchPipelineBase))
		}
	}
}

func TestEqualPipelineInputsGiveOneVersion(t *testing.T) {
	t.Parallel()
	again := api.SearchPipelineInputsForTest{EmbeddedTextVersion: refs.EmbeddedTextVersion, EmbedderIdentity: embed.BedrockModel}
	again.BuildCommit = searchPipelineBase.BuildCommit
	if first, second := api.SearchPipelineVersionForTest(searchPipelineBase), api.SearchPipelineVersionForTest(again); first != second {
		t.Fatalf("two equal inputs give the versions %s and %s, want one", first, second)
	}
	for _, inputs := range []api.SearchPipelineInputsForTest{searchPipelineBase, {}} {
		if version := api.SearchPipelineVersionForTest(inputs); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(version) {
			t.Errorf("the version of %+v is %q, want 16 lower-case hex characters", inputs, version)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{BuildCommit: commit, Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := apitest.SearchIDOf(t, "a search on a stamped server", apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=lighthouse", "alice", "")))
	api.ServerDetachedForTest(served).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := api.SearchPipelineVersionForTest(api.SearchPipelineInputsForTest{BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbeddedTextVersion: refs.EmbeddedTextVersion})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := api.SearchPipelineVersionForTest(api.SearchPipelineInputsForTest{EmbeddedTextVersion: refs.EmbeddedTextVersion}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
