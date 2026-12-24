package servicerelay

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var operatorRouteFixture = flag.String("operator-route-fixture", "testdata/operator-route.yml", "path to the operator models.yml fixture")

type operatorRoute struct {
	Providers map[string]struct {
		BaseURL string `yaml:"baseUrl"`
		APIKey  string `yaml:"apiKey"`
		Models  []struct {
			BaseURL string `yaml:"baseUrl"`
		} `yaml:"models"`
	} `yaml:"providers"`
}

func TestRewriteRouteMovesEveryProviderToTheRelay(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(*operatorRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	const relay = "http://127.0.0.1:13400"
	out, err := RewriteRoute(data, relay)
	if err != nil {
		t.Fatal(err)
	}
	var before, got operatorRoute
	if yaml.Unmarshal(data, &before) != nil || yaml.Unmarshal(out, &got) != nil {
		t.Fatal("cannot read operator route YAML")
	}
	in, rewritten := before.Providers["openai"].Models, got.Providers["openai"].Models
	if len(in) == 0 || in[0].BaseURL == "" || len(rewritten) == 0 {
		t.Fatal("expected an explicit OpenAI model URL in the input and output")
	}
	saved := rewritten[0].BaseURL
	rewritten[0].BaseURL = in[0].BaseURL
	if err := checkOperatorRoute(got); err == nil || err.Error() != "openai model 1 did not use the relay with its expected path" {
		t.Fatalf("control with one OpenAI override left unchanged: %v", err)
	}
	rewritten[0].BaseURL = saved
	if err := checkOperatorRoute(got); err != nil {
		t.Fatal(err)
	}
}

func checkOperatorRoute(got operatorRoute) error {
	const root, v1 = "http://127.0.0.1:13400", "http://127.0.0.1:13400/v1"
	want := []struct {
		name, providerURL, modelURL string
		models                      int
	}{
		{"anthropic", root, "", 9},
		{"openai", v1, v1, 4},
		{"moonshot", v1, v1, 1},
		{"google", v1, v1, 2},
	}
	if len(got.Providers) != len(want) {
		return fmt.Errorf("operator route has %d providers, want %d", len(got.Providers), len(want))
	}
	for _, entry := range want {
		provider, ok := got.Providers[entry.name]
		if !ok || provider.BaseURL != entry.providerURL || provider.APIKey != "actor-dpop-relay" {
			return fmt.Errorf("%s provider did not use the relay with its expected path and placeholder", entry.name)
		}
		if len(provider.Models) != entry.models {
			return fmt.Errorf("%s provider has %d models, want %d", entry.name, len(provider.Models), entry.models)
		}
		for i, model := range provider.Models {
			if model.BaseURL != entry.modelURL {
				return fmt.Errorf("%s model %d did not use the relay with its expected path", entry.name, i+1)
			}
		}
	}
	return nil
}

func TestRewriteRoutePreservesModelSettingsAndCatalogOverrides(t *testing.T) {
	t.Parallel()
	const models = `providers:
  anthropic:
    baseUrl: https://gateway.example
    apiKey: '!cat /run/old-key'
    api: anthropic-messages
  openai:
    baseUrl: https://GATEWAY.example:443/v1
    models:
      - id: responses
        baseUrl: https://gateway.example/v1
        api: openai-responses
      - id: inherited
    modelOverrides:
      catalog: {contextWindow: 8192}
`
	out, err := RewriteRoute([]byte(models), "http://127.0.0.1:13400")
	if err != nil {
		t.Fatal(err)
	}
	type route struct {
		BaseURL string `yaml:"baseUrl"`
		APIKey  string `yaml:"apiKey"`
		API     string `yaml:"api"`
	}
	var got struct {
		Providers map[string]struct {
			Route          route `yaml:",inline"`
			Models         []route
			ModelOverrides map[string]struct {
				ContextWindow int `yaml:"contextWindow"`
			} `yaml:"modelOverrides"`
		} `yaml:"providers"`
	}
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Providers["anthropic"].Route != (route{"http://127.0.0.1:13400", "actor-dpop-relay", "anthropic-messages"}) {
		t.Error("Anthropic must use the relay with its original API and the placeholder key")
	}
	openai := got.Providers["openai"]
	if openai.Route != (route{"http://127.0.0.1:13400/v1", "actor-dpop-relay", ""}) {
		t.Error("OpenAI must use the relay, keeping /v1 and adding the placeholder key")
	}
	if len(openai.Models) != 2 || openai.Models[0] != (route{"http://127.0.0.1:13400/v1", "", "openai-responses"}) || openai.Models[1] != (route{}) {
		t.Error("the model-specific route must also use the relay, and a model with no override must still inherit")
	}
	if got := openai.ModelOverrides["catalog"].ContextWindow; got != 8192 {
		t.Error("the catalog model's context window changed while rewriting routes")
	}
}

func TestRewriteRouteRefusesAProviderWithNoBaseURL(t *testing.T) {
	t.Parallel()
	const models = `providers:
  first: {baseUrl: 'https://gateway.example/v1'}
  second:
    models:
      - {id: routed, baseUrl: 'https://gateway.example/v1'}
`
	out, err := RewriteRoute([]byte(models), "http://127.0.0.1:13400")
	if err == nil || !strings.Contains(err.Error(), "second") || len(out) != 0 {
		t.Fatalf("expected a refusal naming the unrouted provider and no rewritten route; got %d bytes and error %v", len(out), err)
	}
}

func TestRewriteRouteRefusesRoutesThatCannotShareTheRelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, models, want string }{
		{"provider origin", `providers:
  first: {baseUrl: "https://gateway.example/v1"}
  second: {baseUrl: "https://other.example/v1"}
`, "different origins"},
		{"model origin", `providers:
  first: {baseUrl: "https://gateway.example/v1", models: [{id: other, baseUrl: "https://other.example/v1"}]}
`, "different origins"},
		{"base URL query", `providers:
  first: {baseUrl: "https://gateway.example/v1?key=old"}
`, "baseUrl must not include a query"},
		{"provider compaction endpoint", `providers:
  first: {baseUrl: "https://gateway.example/v1", remoteCompaction: {endpoint: "https://gateway.example/compact"}}
`, "remoteCompaction.endpoint"},
		{"model compaction endpoint", `providers:
  first: {baseUrl: "https://gateway.example/v1", models: [{id: model, remoteCompaction: {v2Endpoint: "https://gateway.example/compact"}}]}
`, "remoteCompaction.v2Endpoint"},
		{"catalog compaction endpoint", `providers:
  first: {baseUrl: "https://gateway.example/v1", modelOverrides: {model: {remoteCompaction: {streamingEndpoint: "https://gateway.example/compact"}}}}
`, "remoteCompaction.streamingEndpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := RewriteRoute([]byte(tc.models), "http://127.0.0.1:13400")
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(out) != 0 {
				t.Fatalf("expected a refusal containing %q and no rewritten route; got %d bytes and error %v", tc.want, len(out), err)
			}
		})
	}
}
