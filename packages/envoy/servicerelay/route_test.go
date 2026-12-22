package servicerelay

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRewriteRouteMovesEveryProviderToTheRelay(t *testing.T) {
	t.Parallel()
	const models = `providers:
  anthropic:
    baseUrl: https://gateway.example
    apiKey: '!cat /run/old-key'
    api: anthropic-messages
  openai:
    baseUrl: https://gateway.example/v1
    models:
      - id: responses
        baseUrl: https://gateway.example/v1
        api: openai-responses
      - id: inherited
    modelOverrides:
      catalog: {baseUrl: 'https://gateway.example/v2', contextWindow: 8192}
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
			ModelOverrides map[string]route `yaml:"modelOverrides"`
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
	if got := openai.ModelOverrides["catalog"].BaseURL; got != "http://127.0.0.1:13400/v2" {
		t.Error("the catalog model's override must use the relay with its own path")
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
