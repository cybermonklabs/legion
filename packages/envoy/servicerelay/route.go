package servicerelay

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	relayAPIKeyPlaceholder = "actor-dpop-relay"
	providerEntry          = true
	modelEntry             = false
)

type providerRoute struct {
	Models []map[string]any `yaml:"models,omitempty"`
	Other  map[string]any   `yaml:",inline"`
}

type routeRewriter struct {
	relay, source *url.URL
}

// RewriteRoute moves an Oh My Pi models.yml to the relay, preserving each route's
// path and replacing the provider's credential with a non-secret placeholder.
// The input must use one origin, without base URL queries or explicit compaction endpoints.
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
	rewrite := routeRewriter{relay: relay}
	for _, name := range slices.Sorted(maps.Keys(doc.Providers)) {
		p := doc.Providers[name]
		if err := rewrite.entry(p.Other, providerEntry); err != nil {
			return nil, fmt.Errorf("provider %q: %w", name, err)
		}
		for i, model := range p.Models {
			if err := rewrite.entry(model, modelEntry); err != nil {
				return nil, fmt.Errorf("provider %q, model %d: %w", name, i+1, err)
			}
		}
		overrides, _ := p.Other["modelOverrides"].(map[string]any)
		for _, id := range slices.Sorted(maps.Keys(overrides)) {
			fields, _ := overrides[id].(map[string]any)
			if err := refuseCompactionEndpoints(fields); err != nil {
				return nil, fmt.Errorf("provider %q, model override %q: %w", name, id, err)
			}
		}
	}
	return yaml.Marshal(doc)
}

func (r *routeRewriter) entry(fields map[string]any, isProvider bool) error {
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
		if u.ForceQuery || u.RawQuery != "" {
			return errors.New("baseUrl must not include a query")
		}
		if prev := r.source; prev == nil {
			r.source = u
		} else if prev.Scheme != u.Scheme || !strings.EqualFold(prev.Hostname(), u.Hostname()) || originPort(prev) != originPort(u) {
			return errors.New("baseUrls name different origins, but the relay forwards to one")
		}
		route := *r.relay
		route.Path, route.RawPath = u.Path, u.RawPath
		fields["baseUrl"] = route.String()
	}
	if _, present := fields["apiKey"]; present || isProvider {
		fields["apiKey"] = relayAPIKeyPlaceholder
	}
	return refuseCompactionEndpoints(fields)
}

func originPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func refuseCompactionEndpoints(fields map[string]any) error {
	compaction, _ := fields["remoteCompaction"].(map[string]any)
	for _, key := range [...]string{"endpoint", "v2Endpoint", "streamingEndpoint"} {
		if _, set := compaction[key]; set {
			return fmt.Errorf("remoteCompaction.%s is not supported through the relay", key)
		}
	}
	return nil
}
