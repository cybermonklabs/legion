package manifest_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

func TestManifestReplacementSources(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*manifest.Manifest)
		invalid bool
	}{
		{name: "bare key"},
		{name: "versioned key", change: func(m *manifest.Manifest) { m.ReplacementSources[0].Old.Version = "v1.0.0" }},
		{name: "not a fold", invalid: true, change: func(m *manifest.Manifest) {
			m.Kind = manifest.FileRename
			m.Destinations = []string{"b", "b/nested"}
			m.Module = ""
		}},
		{name: "owner outside sources", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Owner = "other/go.mod" }},
		{name: "owner absent", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Owner = "" }},
		{name: "repeated source", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Replicas = []string{"a/go.mod"} }},
		{name: "parent path", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Owner = "../a/go.mod" }},
		{name: "not metadata", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Owner = "a/source.go" }},
		{name: "invalid old version", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Old.Version = "not-a-version" }},
		{name: "invalid old path", invalid: true, change: func(m *manifest.Manifest) { m.ReplacementSources[0].Old.Path = "bad path" }},
		{name: "local stale target", invalid: true, change: func(m *manifest.Manifest) {
			m.ReplacementSources[0].Stale[0].Target = manifest.ModuleVersion{Path: "../fork"}
		}},
		{name: "literal override", invalid: true, change: func(m *manifest.Manifest) { m.Replace = []string{"example.com/old=example.com/fork@v1.2.0"} }},
		{name: "versioned literal override", invalid: true, change: func(m *manifest.Manifest) { m.Replace = []string{"example.com/old@v1.0.0=example.com/fork@v1.2.0"} }},
		{name: "repeated logical path", invalid: true, change: func(m *manifest.Manifest) {
			m.ReplacementSources = append(m.ReplacementSources, m.ReplacementSources[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := manifest.Manifest{ID: "20261226000000-source", Kind: manifest.ModuleMerge, Sources: []string{"a", "a/nested"}, Module: "example.com/root", Writes: []string{"**"},
				ReplacementSources: []manifest.ReplacementSources{{Old: manifest.ModuleVersion{Path: "example.com/old"}, Owner: "a/go.mod", Stale: []manifest.StaleReplacement{{Source: "a/nested/go.mod", Target: manifest.ModuleVersion{Path: "example.com/fork", Version: "v1.2.0"}}}}}}
			if tc.change != nil {
				tc.change(&m)
			}
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			got, err := manifest.Parse(data)
			if (err != nil) != tc.invalid {
				t.Fatalf("Parse = %+v, %v; invalid = %v", got, err, tc.invalid)
			}
		})
	}
	for _, extra := range []string{`"replacement_sources":[]`, `"replacement_sources":null`, `"replacement_sources":[{"old":{"path":"example.com/old","Version":""},"owner":"a/go.mod"}]`} {
		_, err := manifest.Parse([]byte(`{"id":"20261226000000-source","kind":"module_merge","sources":["a"],"module":"example.com/root","writes":["**"],` + extra + `}`))
		if err == nil {
			t.Fatalf("accepted invalid source policy %s", extra)
		}
	}
}
