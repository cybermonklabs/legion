//go:build testhooks

package serverentry_test

import (
	"encoding/json"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/serverentry"
)

func buildInfo(version string, settings ...string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		info := &debug.BuildInfo{Main: debug.Module{Path: "example.test/server", Version: version}}
		for i := 0; i+1 < len(settings); i += 2 {
			info.Settings = append(info.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return info, true
	}
}

func metadata(t *testing.T, id serverentry.BuildIdentity) map[string]any {
	t.Helper()
	var record map[string]any
	if err := json.Unmarshal(id.Metadata, &record); err != nil {
		t.Fatalf("metadata %q: %v", id.Metadata, err)
	}
	return record
}

func TestVersionBuildInfo(t *testing.T) {
	const revision = "0123456789abcdef0123456789abcdef01234567"
	production := serverentry.BuildIdentity{VersionText: "v23.31.1 (9f8e7d6)", Metadata: json.RawMessage(`{"release":"v23.31.1","revision":"9f8e7d6"}`)}

	t.Run("production first", func(t *testing.T) {
		got, err := serverentry.ResolveBuildIdentityFrom(production, buildInfo("v9.9.9", "vcs.revision", revision))
		if err != nil || got.VersionText != production.VersionText || string(got.Metadata) != string(production.Metadata) {
			t.Fatalf("got %q %s, %v; want the production identity unchanged", got.VersionText, got.Metadata, err)
		}
	})
	t.Run("production refused", func(t *testing.T) {
		for name, id := range map[string]serverentry.BuildIdentity{
			"version text alone": {VersionText: "v1"},
			"metadata alone":     {Metadata: json.RawMessage(`{"release":"v1"}`)},
			"metadata array":     {VersionText: "v1", Metadata: json.RawMessage(`["v1"]`)},
			"metadata null":      {VersionText: "v1", Metadata: json.RawMessage(`null`)},
			"metadata not JSON":  {VersionText: "v1", Metadata: json.RawMessage(`release v1`)},
			"line break":         {VersionText: "v1\nv2", Metadata: json.RawMessage(`{}`)},
			"blank version text": {VersionText: " \t", Metadata: json.RawMessage(`{}`)},
			"blank metadata":     {VersionText: "v1", Metadata: json.RawMessage(" \n")},
			"blank text alone":   {VersionText: " "},
			"blank meta alone":   {Metadata: json.RawMessage(" ")},
			"metadata not UTF-8": {VersionText: "v1", Metadata: json.RawMessage("{\"release\":\"v1\xff\"}")},
			"text not UTF-8":     {VersionText: "v1\xff", Metadata: json.RawMessage(`{}`)},
		} {
			if got, err := serverentry.ResolveBuildIdentityFrom(id, buildInfo("v9.9.9")); err == nil {
				t.Fatalf("%s: got %q %s; want an error, not Go's or a development identity", name, got.VersionText, got.Metadata)
			}
		}
	})
	for _, c := range []struct {
		name, version string
		settings      []string
		wantText      string
		wantMeta      map[string]any
	}{
		{"module release", "v1.2.3", []string{"vcs.revision", revision}, "v1.2.3", map[string]any{"source": "go-build-info", "module": "example.test/server", "version": "v1.2.3"}},
		{"pseudo-version", "v0.0.0-20261231120000-0123456789ab", []string{"vcs.revision", revision, "vcs.modified", "false"}, "revision " + revision, map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": false}},
		{"pre-release pseudo-version", "v1.2.4-0.20261231120000-0123456789ab+dirty", []string{"vcs.revision", revision, "vcs.modified", "true"}, "revision " + revision + " (modified)", map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": true}},
		{"dirty release", "v1.2.3+dirty", []string{"vcs.revision", revision, "vcs.modified", "true"}, "revision " + revision + " (modified)", map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": true}},
		{"dirty incompatible release", "v2.1.3+incompatible.dirty", []string{"vcs.revision", revision, "vcs.modified", "true"}, "revision " + revision + " (modified)", map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": true}},
		{"incompatible release", "v2.1.3+incompatible", []string{"vcs.revision", revision}, "v2.1.3+incompatible", map[string]any{"source": "go-build-info", "module": "example.test/server", "version": "v2.1.3+incompatible"}},
		{"incompatible pseudo-version", "v2.0.0-20261231120000-0123456789ab+incompatible", []string{"vcs.revision", revision}, "revision " + revision, map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": false}},
		{"release pseudo-version", "v1.2.4-0.20261231120000-0123456789ab", []string{"vcs.revision", revision}, "revision " + revision, map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": false}},
		{"tagged pre-release with a timestamp", "v1.2.3-20261231120000-0123456789ab", []string{"vcs.revision", revision}, "v1.2.3-20261231120000-0123456789ab", map[string]any{"source": "go-build-info", "module": "example.test/server", "version": "v1.2.3-20261231120000-0123456789ab"}},
		{"devel with revision", "(devel)", []string{"vcs.revision", revision}, "revision " + revision, map[string]any{"source": "go-build-info", "module": "example.test/server", "revision": revision, "modified": false}},
		{"devel alone", "(devel)", nil, serverentry.DevelopmentVersion, map[string]any{"source": "development"}},
		{"modified before the first commit", "", []string{"vcs.modified", "true"}, serverentry.DevelopmentVersion + " (modified)", map[string]any{"source": "development", "modified": true}},
		{"unmodified before the first commit", "(devel)", []string{"vcs.modified", "false"}, serverentry.DevelopmentVersion, map[string]any{"source": "development", "modified": false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := serverentry.ResolveBuildIdentityFrom(serverentry.BuildIdentity{}, buildInfo(c.version, c.settings...))
			if err != nil || got.VersionText != c.wantText {
				t.Fatalf("got %q, %v; want %q", got.VersionText, err, c.wantText)
			}
			record := metadata(t, got)
			if len(record) != len(c.wantMeta) {
				t.Fatalf("metadata %v; want %v", record, c.wantMeta)
			}
			for key, want := range c.wantMeta {
				if record[key] != want {
					t.Fatalf("metadata %v; want %v", record, c.wantMeta)
				}
			}
		})
	}
	t.Run("no build information", func(t *testing.T) {
		got, err := serverentry.ResolveBuildIdentityFrom(serverentry.BuildIdentity{}, func() (*debug.BuildInfo, bool) { return nil, false })
		if err != nil || got.VersionText != serverentry.DevelopmentVersion || metadata(t, got)["source"] != "development" {
			t.Fatalf("got %q %s, %v; want the development identity", got.VersionText, got.Metadata, err)
		}
	})
	t.Run("running build", func(t *testing.T) {
		got, err := serverentry.ResolveBuildIdentity(serverentry.BuildIdentity{})
		if err != nil || strings.TrimSpace(got.VersionText) == "" || strings.ContainsAny(got.VersionText, "\r\n") || metadata(t, got)["source"] == nil {
			t.Fatalf("got %q %s, %v; want a one-line version and a record naming its source", got.VersionText, got.Metadata, err)
		}
	})
}
