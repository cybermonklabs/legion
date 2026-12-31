// Package openapifilestest reads the committed OpenAPI documents for tests.
package openapifilestest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/openapifiles"
)

// Read is the document that path names, assembled from its committed entry files.
func Read(path string) ([]byte, error) {
	files, err := openapifiles.Entries(path)
	if err != nil {
		return nil, err
	}
	return assemble(files)
}

func assemble(files map[string][]byte) ([]byte, error) {
	var err error
	var document map[string]json.RawMessage
	if err := json.Unmarshal(files["metadata.json"], &document); err != nil {
		return nil, err
	}
	paths := make(map[string]json.RawMessage)
	var components map[string]map[string]json.RawMessage
	if err := json.Unmarshal(document["components"], &components); err != nil {
		return nil, err
	}
	for name, data := range files {
		if name == "metadata.json" {
			continue
		}
		parts := strings.Split(filepath.ToSlash(name), "/")
		key, err := url.PathUnescape(strings.TrimSuffix(parts[len(parts)-1], ".json"))
		if err != nil {
			return nil, err
		}
		switch {
		case len(parts) == 2 && parts[0] == "paths":
			paths[key] = data
		case len(parts) == 3 && parts[0] == "components":
			section, err := url.PathUnescape(parts[1])
			if err != nil {
				return nil, err
			}
			if components[section] == nil {
				return nil, fmt.Errorf("unknown component section %s", section)
			}
			components[section][key] = data
		default:
			return nil, fmt.Errorf("unexpected OpenAPI entry %s", name)
		}
	}
	document["paths"], err = json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	document["components"], err = json.Marshal(components)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(struct {
		OpenAPI     json.RawMessage `json:"openapi"`
		Info        json.RawMessage `json:"info"`
		Paths       json.RawMessage `json:"paths"`
		Components  json.RawMessage `json:"components"`
		Invocations json.RawMessage `json:"x-dispatch-invocations,omitempty"`
	}{document["openapi"], document["info"], document["paths"], document["components"], document["x-dispatch-invocations"]}, "", "  ")
	return append(data, '\n'), err
}
