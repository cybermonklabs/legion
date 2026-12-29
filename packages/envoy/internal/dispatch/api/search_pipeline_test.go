package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var searchPipelineBase = searchPipelineInputs{
	BuildCommit:         "0123456789abcdef0123456789abcdef01234567",
	EmbedderIdentity:    embed.BedrockModel,
	EmbeddedTextVersion: refs.EmbeddedTextVersion,
}

var searchPipelineChanges = map[string]func(*searchPipelineInputs){
	"BuildCommit": func(inputs *searchPipelineInputs) { inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98" },
	"EmbedderIdentity": func(inputs *searchPipelineInputs) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbeddedTextVersion": func(inputs *searchPipelineInputs) { inputs.EmbeddedTextVersion = refs.EmbeddedTextVersion + 1 },
	"HedgeIdentity": func(inputs *searchPipelineInputs) {
		inputs.HedgeIdentity = "azure:example.services.ai.azure.com/eval-embed-v-4-0"
	},
	"KeepWarmInterval": func(inputs *searchPipelineInputs) { inputs.KeepWarmInterval = 45 * time.Second },
	"KeepWarmIdentity": func(inputs *searchPipelineInputs) {
		inputs.KeepWarmIdentity = "azure:example.services.ai.azure.com/embed-v-4-0"
	},
	"RerankerIdentity":     func(inputs *searchPipelineInputs) { inputs.RerankerIdentity = "reverse" },
	"RerankerTimeout":      func(inputs *searchPipelineInputs) { inputs.RerankerTimeout = time.Second },
	"RerankerDepth":        func(inputs *searchPipelineInputs) { inputs.RerankerDepth = searchRerankDepth },
	"RerankerCharacters":   func(inputs *searchPipelineInputs) { inputs.RerankerCharacters = searchRerankCharacters },
	"RerankerPassageWords": func(inputs *searchPipelineInputs) { inputs.RerankerPassageWords = searchRerankPassageWords },
	"RerankerPassageRunes": func(inputs *searchPipelineInputs) { inputs.RerankerPassageRunes = searchRerankPassageCharacters },
}

func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	for name, change := range searchPipelineChanges {
		changed := searchPipelineBase
		change(&changed)
		if searchPipelineVersion(changed) == searchPipelineVersion(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, searchPipelineVersion(searchPipelineBase))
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
	inputs := searchPipelineInputsOf(Deps{Embedder: primary, HedgeEmbedder: hedge, EmbedKeepWarmInterval: 45 * time.Second, EmbedKeepWarmIdentity: hedge.Identity()})
	if inputs.HedgeIdentity != hedge.Identity() || inputs.KeepWarmInterval != 45*time.Second || inputs.KeepWarmIdentity != hedge.Identity() {
		t.Errorf("the inputs of a server with the hedge and a warm-other keep-warm are %+v, want the hedge's identity, 45s and the hedge's identity", inputs)
	}
	for name, deps := range map[string]Deps{
		"no deployment": {Embedder: primary, EmbedKeepWarmInterval: 45 * time.Second},
		"no interval":   {Embedder: primary, EmbedKeepWarmIdentity: primary.Identity()},
	} {
		if inputs := searchPipelineInputsOf(deps); inputs.KeepWarmInterval != 0 || inputs.KeepWarmIdentity != "" {
			t.Errorf("%s: the inputs name the keep-warm %s %q, want none", name, inputs.KeepWarmInterval, inputs.KeepWarmIdentity)
		}
	}
	plain := searchPipelineInputsOf(Deps{BuildCommit: searchPipelineBase.BuildCommit, Embedder: primary})
	older, _ := json.Marshal(struct {
		BuildCommit         string
		EmbedderIdentity    string
		EmbeddedTextVersion int
	}{plain.BuildCommit, plain.EmbedderIdentity, plain.EmbeddedTextVersion})
	sum := sha256.Sum256(older)
	if want := hex.EncodeToString(sum[:])[:searchPipelineVersionHex]; searchPipelineVersion(plain) != want {
		t.Errorf("a server with no hedge and no keep-warm records %s, want %s, the version of the three older inputs", searchPipelineVersion(plain), want)
	}
}
func TestEqualPipelineInputsGiveOneVersion(t *testing.T) {
	t.Parallel()
	again := searchPipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion, EmbedderIdentity: embed.BedrockModel}
	again.BuildCommit = searchPipelineBase.BuildCommit
	if first, second := searchPipelineVersion(searchPipelineBase), searchPipelineVersion(again); first != second {
		t.Fatalf("two equal inputs give the versions %s and %s, want one", first, second)
	}
	for _, inputs := range []searchPipelineInputs{searchPipelineBase, {}} {
		if version := searchPipelineVersion(inputs); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(version) {
			t.Errorf("the version of %+v is %q, want 16 lower-case hex characters", inputs, version)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{buildCommit: commit, embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := searchIDOf(t, "a search on a stamped server", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := searchPipelineVersion(searchPipelineInputs{BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbeddedTextVersion: refs.EmbeddedTextVersion})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := searchPipelineVersion(searchPipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
