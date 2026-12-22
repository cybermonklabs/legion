package servicerelay

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"

	"gopkg.in/yaml.v3"
)

const (
	relayAPIKeyPlaceholder = "actor-dpop-relay"
	providerEntry          = true
	modelEntry             = false
)

type providerRoute struct {
	Models    []map[string]any          `yaml:"models,omitempty"`
	Overrides map[string]map[string]any `yaml:"modelOverrides,omitempty"`
	Other     map[string]any            `yaml:",inline"`
}

// RewriteRoute moves an Oh My Pi models.yml to the relay, preserving each route's
// path and replacing the provider's credential with a non-secret placeholder.
func RewriteRoute(models []byte, base string) ([]byte, error) {
	relay, err := url.Parse(base)
	if err != nil || (relay.Scheme != "http" && relay.Scheme != "https") || !isOrigin(relay) {
		return nil, errors.New("model relay base URL must be an HTTP or HTTPS origin")
	}
	var doc struct {
		Providers map[string]providerRoute `yaml:"providers"`
		Other     map[string]any           `yaml:",inline"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(models))
	if err := decoder.Decode(&doc); err != nil {
		return nil, errors.New("cannot read the models YAML")
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("models YAML must contain one document")
	}
	if len(doc.Providers) == 0 {
		return nil, errors.New("models YAML has no providers to route to the relay")
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Providers)) {
		p := doc.Providers[name]
		if err := rewriteEntry(p.Other, relay, providerEntry); err != nil {
			return nil, fmt.Errorf("provider %q: %w", name, err)
		}
		for i, model := range p.Models {
			if err := rewriteEntry(model, relay, modelEntry); err != nil {
				return nil, fmt.Errorf("provider %q, model %d: %w", name, i+1, err)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(p.Overrides)) {
			if err := rewriteEntry(p.Overrides[id], relay, modelEntry); err != nil {
				return nil, fmt.Errorf("provider %q, model override %q: %w", name, id, err)
			}
		}
	}
	return yaml.Marshal(doc)
}

func rewriteEntry(fields map[string]any, relay *url.URL, isProvider bool) error {
	raw, present := fields["baseUrl"]
	if present || isProvider {
		base, ok := raw.(string)
		if !ok || base == "" {
			return errors.New("missing baseUrl")
		}
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" {
			return errors.New("baseUrl must be an HTTP or HTTPS URL")
		}
		route := *relay
		route.Path, route.RawPath = u.Path, u.RawPath
		fields["baseUrl"] = route.String()
	}
	if _, present := fields["apiKey"]; present || isProvider {
		fields["apiKey"] = relayAPIKeyPlaceholder
	}
	return nil
}
