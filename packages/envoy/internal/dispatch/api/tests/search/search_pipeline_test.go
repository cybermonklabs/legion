//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/azurefoundry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
)

var searchPipelineBase = search.SearchPipelineInputsForTest{
	BuildCommit:         "0123456789abcdef0123456789abcdef01234567",
	EmbedderIdentity:    embed.BedrockModel,
	EmbeddedTextVersion: refs.EmbeddedTextVersion,
}

var searchPipelineChanges = map[string]func(*search.SearchPipelineInputsForTest){
	"BuildCommit": func(inputs *search.SearchPipelineInputsForTest) {
		inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98"
	},
	"EmbedderIdentity": func(inputs *search.SearchPipelineInputsForTest) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbeddedTextVersion": func(inputs *search.SearchPipelineInputsForTest) {
		inputs.EmbeddedTextVersion = refs.EmbeddedTextVersion + 1
	},
	"HedgeIdentity": func(inputs *search.SearchPipelineInputsForTest) {
		inputs.HedgeIdentity = "azure:example.services.ai.azure.com/eval-embed-v-4-0"
	},
	"KeepWarmInterval": func(inputs *search.SearchPipelineInputsForTest) { inputs.KeepWarmInterval = 45 * time.Second },
	"KeepWarmIdentity": func(inputs *search.SearchPipelineInputsForTest) {
		inputs.KeepWarmIdentity = "azure:example.services.ai.azure.com/embed-v-4-0"
	},
	"RerankerIdentity":  func(inputs *search.SearchPipelineInputsForTest) { inputs.RerankerIdentity = "reverse" },
	"RerankerTimeout":   func(inputs *search.SearchPipelineInputsForTest) { inputs.RerankerTimeout = time.Second },
	"RerankEverySearch": func(inputs *search.SearchPipelineInputsForTest) { inputs.RerankEverySearch = true },
	"OneKeywordList":    func(inputs *search.SearchPipelineInputsForTest) { inputs.OneKeywordList = true },
	"OneListRestricted": func(inputs *search.SearchPipelineInputsForTest) { inputs.OneListRestricted = true },
}

func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	for name, change := range searchPipelineChanges {
		changed := searchPipelineBase
		change(&changed)
		if search.SearchPipelineVersionForTest(changed) == search.SearchPipelineVersionForTest(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, search.SearchPipelineVersionForTest(searchPipelineBase))
		}
	}
}

// A server's pipeline inputs name the second call's deployment and the keep-warm where they are
// set, so turning either on or off records a version of its own; a keep-warm with no deployment or
// no interval runs nothing and names nothing. With none of them set, the version is the one the
// three older inputs alone gave, so a deployment that sets none records what it recorded before.
func TestThePipelineInputsNameTheHedgeAndTheKeepWarmWhereTheyRun(t *testing.T) {
	t.Parallel()
	primary, err := embed.NewAzure(embed.AzureConfig{Endpoint: "https://embed.example/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000, APIKey: "k"})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	hedge := primary.ForDeployment("eval-embed-v-4-0")
	inputs := search.SearchPipelineInputsOfForTest(core.Deps{
		Embedder: primary,
		SearchDeps: core.SearchDeps{
			HedgeEmbedder: hedge, EmbedKeepWarmInterval: 45 * time.Second, EmbedKeepWarmIdentity: hedge.Identity(),
		},
	})
	if inputs.HedgeIdentity != hedge.Identity() || inputs.KeepWarmInterval != 45*time.Second || inputs.KeepWarmIdentity != hedge.Identity() {
		t.Errorf("the inputs of a server with the hedge and a warm-other keep-warm are %+v, want the hedge's identity, 45s and the hedge's identity", inputs)
	}
	for name, deps := range map[string]core.Deps{
		"no deployment": {Embedder: primary, SearchDeps: core.SearchDeps{EmbedKeepWarmInterval: 45 * time.Second}},
		"no interval":   {Embedder: primary, SearchDeps: core.SearchDeps{EmbedKeepWarmIdentity: primary.Identity()}},
	} {
		if inputs := search.SearchPipelineInputsOfForTest(deps); inputs.KeepWarmInterval != 0 || inputs.KeepWarmIdentity != "" {
			t.Errorf("%s: the inputs name the keep-warm %s %q, want none", name, inputs.KeepWarmInterval, inputs.KeepWarmIdentity)
		}
	}
	plain := search.SearchPipelineInputsOfForTest(core.Deps{BuildCommit: searchPipelineBase.BuildCommit, Embedder: primary})
	older, _ := json.Marshal(struct {
		BuildCommit         string
		EmbedderIdentity    string
		EmbeddedTextVersion int
	}{plain.BuildCommit, plain.EmbedderIdentity, plain.EmbeddedTextVersion})
	sum := sha256.Sum256(older)
	if want := hex.EncodeToString(sum[:])[:16]; search.SearchPipelineVersionForTest(plain) != want {
		t.Errorf("a server with no hedge and no keep-warm records %s, want %s, the version of the three older inputs", search.SearchPipelineVersionForTest(plain), want)
	}
}

// Two reranker endpoints of one host that differ only in path can serve two models, so each gives
// a pipeline version of its own; one endpoint, with or without its last slash, gives one version.
func TestTheRerankerEndpointsPathChangesThePipelineVersion(t *testing.T) {
	t.Parallel()
	version := func(endpoint string) string {
		t.Helper()
		client, err := rerank.NewAzure(rerank.AzureConfig{Endpoint: endpoint, Deployment: "example-rerank", Tokens: azurefoundry.TokensForTest{Value: "t"}})
		if err != nil {
			t.Fatalf("NewAzure(%s): %v", endpoint, err)
		}
		return search.SearchPipelineVersionForTest(search.SearchPipelineInputsOfForTest(core.Deps{SearchDeps: core.SearchDeps{
			SearchReranking: core.SearchReranking{Client: client, Timeout: time.Second},
		}}))
	}
	first, again, other := version("https://gateway.example/rerank-a"), version("https://gateway.example/rerank-a/"), version("https://gateway.example/rerank-b")
	if first != again {
		t.Errorf("one endpoint gives the versions %s and %s, want one", first, again)
	}
	if first == other {
		t.Errorf("the endpoints /rerank-a and /rerank-b of one host give the one version %s, want two", first)
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}},
		BuildCommit:       commit,
	})
	apitest.CreateInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := apitest.SearchIDOf(t, "a search on a stamped server", apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=lighthouse", "alice", "")))
	api.ServerDetachedForTest(served).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := search.SearchPipelineVersionForTest(search.SearchPipelineInputsForTest{BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbeddedTextVersion: refs.EmbeddedTextVersion})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := search.SearchPipelineVersionForTest(search.SearchPipelineInputsForTest{EmbeddedTextVersion: refs.EmbeddedTextVersion}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
