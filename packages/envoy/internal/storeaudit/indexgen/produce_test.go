package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	lintsites "github.com/sjawhar/envoy/internal/lint/storesites"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexCompositionRequiresSameObligation(t *testing.T) {
	key := register.SiteKey{Package: "github.com/sjawhar/envoy/internal/shared", Function: "Invoke", Call: "shared.Lookup", Store: "S"}
	site := register.IndexedSite{
		Package: key.Package, Function: key.Function, Call: key.Call,
		Origin: register.Origin{Path: "internal/shared/calls.go", Line: 10, Column: 2},
		Keys:   []register.SiteKey{key}, Verbs: []register.Verb{register.VerbInfo},
	}
	for _, row := range []struct {
		name   string
		change func(*register.IndexedSite)
	}{
		{"key", func(site *register.IndexedSite) {
			site.Keys = []register.SiteKey{key}
			site.Keys[0].Ordinal++
		}},
		{"origin", func(site *register.IndexedSite) { site.Origin.Column++ }},
		{"verbs", func(site *register.IndexedSite) { site.Verbs = []register.Verb{register.VerbDelete} }},
		{"role", func(site *register.IndexedSite) { site.Role = register.RoleObjectLink }},
		{"native API", func(site *register.IndexedSite) { site.NativeAPI = "github.com/nats-io/nats.go" }},
		{"native calls", func(site *register.IndexedSite) {
			site.NativeCalls = []string{"(github.com/nats-io/nats.go.JetStreamManager).StreamInfo"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := site
			row.change(&changed)
			first := &register.Index{Version: register.IndexVersion, Packages: []string{key.Package}, Sites: []register.IndexedSite{site}}
			second := &register.Index{Version: register.IndexVersion, Packages: []string{key.Package}, Sites: []register.IndexedSite{changed}}
			if _, err := lintsites.ComposeIndexes(register.Selection{}, []*register.Index{first, second}); err == nil {
				t.Fatal("composition accepted different obligations across roots")
			}
		})
	}
}

func TestProduceRootsGuardsBothOriginalSelections(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/selectedsource"
	const call = "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo"
	for _, row := range []struct {
		name          string
		untagged      bool
		tagged        bool
		missing       string
		staleFunction string
	}{
		{name: "unregistered tagged original", untagged: true, missing: "TAGGED"},
		{name: "unregistered untagged original", tagged: true, missing: "UNTAGGED"},
		{name: "unregistered tagged initializer", untagged: true, tagged: true, missing: "INITIAL"},
		{name: "stale active original", untagged: true, tagged: true, missing: "STALE", staleFunction: "common"},
		{name: "stale tagged original", untagged: true, tagged: true, missing: "STALE", staleFunction: "tagged"},
		{name: "stale same named variants", untagged: true, tagged: true, missing: "STALE", staleFunction: "variant"},
		{name: "stale absent original", untagged: true, tagged: true, missing: "STALE", staleFunction: "absent"},
		{name: "registered originals", untagged: true, tagged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			workspace := t.TempDir()
			module := filepath.Join(workspace, "packages", "envoy")
			work := writeInput(t, workspace, "go.work", "go 1.23.0\nuse ./packages/envoy\n")
			writeInput(t, workspace, "go.work.sum", "")
			t.Setenv("GOWORK", work)
			writeInput(t, module, "go.mod", "module github.com/sjawhar/envoy\n\ngo 1.23.0\nrequire github.com/nats-io/nats.go v0.0.0\nreplace github.com/nats-io/nats.go => ../nats\n")
			writeInput(t, module, "go.sum", "")
			writeInput(t, workspace, "packages/nats/go.mod", "module github.com/nats-io/nats.go\n\ngo 1.23.0\n")
			writeInput(t, workspace, "packages/nats/nats.go", "package nats\ntype JetStreamManager interface { StreamInfo(string) error }\n")
			writeInput(t, module, "internal/storesites/sites.json", "{}\n")
			for _, dir := range []string{
				"internal/lint/storesites",
				"internal/lint/internal/report",
				"internal/storeaudit/indexgen",
				"internal/storeaudit/instrument",
				"internal/lint/storesites/testdata/fixtureregister",
			} {
				if err := os.MkdirAll(filepath.Join(module, filepath.FromSlash(dir)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeInput(t, module, "cmd/selectedsource/main.go", "package main\nfunc main() {}\n")
			writeInput(t, module, "cmd/selectedsource/common.go", `package main
import "github.com/nats-io/nats.go"
func common(js nats.JetStreamManager) {
	js.StreamInfo("COMMON")
}
`)
			writeInput(t, module, "internal/untaggedsource/source.go", "package untaggedsource\n")
			writeInput(t, module, "internal/taggedsource/source.go", "package taggedsource\n")
			writeInput(t, module, "cmd/selectedsource/untagged.go", `//go:build !storeaudit

package main
import (
	"github.com/nats-io/nats.go"
	_ "github.com/sjawhar/envoy/internal/untaggedsource"
)
func untagged(js nats.JetStreamManager) {
	js.StreamInfo("UNTAGGED")
}
func variant() {}
`)
			writeInput(t, module, "cmd/selectedsource/tagged.go", `//go:build storeaudit

package main
import (
	"github.com/nats-io/nats.go"
	_ "github.com/sjawhar/envoy/internal/taggedsource"
)
func tagged(js nats.JetStreamManager) {
	js.StreamInfo("TAGGED")
}
func variant() {}
var client nats.JetStreamManager
var initialized = client.StreamInfo("INITIAL")
`)
			list := register.List{Sites: []register.Site{{
				SiteKey: register.SiteKey{Package: root, Function: "common", Call: call, Store: "COMMON"},
				Verbs:   []register.Verb{register.VerbInfo},
			}}}
			for _, entry := range []struct {
				listed   bool
				function string
				store    string
			}{
				{row.untagged, "untagged", "UNTAGGED"},
				{row.tagged, "tagged", "TAGGED"},
			} {
				if entry.listed {
					list.Sites = append(list.Sites, register.Site{
						SiteKey: register.SiteKey{Package: root, Function: entry.function, Call: call, Store: entry.store},
						Verbs:   []register.Verb{register.VerbInfo},
					})
				}
			}
			initial := register.SiteKey{Package: root, Function: "package-level", Call: call, Store: "INITIAL"}
			if row.missing != "INITIAL" {
				list.Sites = append(list.Sites, register.Site{SiteKey: initial, Verbs: []register.Verb{register.VerbInfo}})
			}
			if row.staleFunction != "" {
				list.Sites = append(list.Sites, register.Site{
					SiteKey: register.SiteKey{Package: root, Function: row.staleFunction, Call: call, Store: "STALE"},
					Verbs:   []register.Verb{register.VerbInfo},
				})
			}
			selection := register.AuditSelection()
			writeInput(t, module, "cmd/selectedsource/platform.go", "//go:build !"+selection.GOOS+`

package main
import "github.com/nats-io/nats.go"
func platform(js nats.JetStreamManager) {
	js.StreamInfo("PLATFORM")
}
`)
			list.Sites = append(list.Sites, register.Site{
				SiteKey: register.SiteKey{Package: root, Function: "platform", Call: call, Store: "PLATFORM"},
				Verbs:   []register.Verb{register.VerbInfo},
			})
			index, err := produceRoots(module, list, selection, []string{root}, nil)
			if row.missing != "" {
				if err == nil {
					t.Fatalf("accepted unregistered original request on %s", row.missing)
				}
				if !strings.Contains(err.Error(), row.missing) || !strings.Contains(err.Error(), call) {
					t.Fatalf("missing %s request failed for another reason: %v", row.missing, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(index.Sites) != 3 {
				t.Fatalf("selected original sites = %+v", index.Sites)
			}
			for _, wanted := range []struct {
				function string
				store    string
				path     string
				line     int
			}{
				{"common", "COMMON", "cmd/selectedsource/common.go", 4},
				{"tagged", "TAGGED", "cmd/selectedsource/tagged.go", 9},
			} {
				key := register.SiteKey{Package: root, Function: wanted.function, Call: call, Store: wanted.store}
				if !slices.ContainsFunc(index.Sites, func(site register.IndexedSite) bool {
					return slices.Equal(site.Keys, []register.SiteKey{key}) &&
						site.Origin == (register.Origin{Path: wanted.path, Line: wanted.line, Column: 15})
				}) {
					t.Fatalf("missing selected original %s: %+v", wanted.function, index.Sites)
				}
			}
			if !slices.ContainsFunc(index.Sites, func(site register.IndexedSite) bool {
				return slices.Equal(site.Keys, []register.SiteKey{initial}) && site.Origin.Path == "cmd/selectedsource/tagged.go"
			}) {
				t.Fatalf("missing selected initializer: %+v", index.Sites)
			}
			if !slices.Contains(index.Packages, "github.com/sjawhar/envoy/internal/taggedsource") ||
				slices.Contains(index.Packages, "github.com/sjawhar/envoy/internal/untaggedsource") {
				t.Fatalf("selected original packages = %v", index.Packages)
			}
			for _, path := range []string{"internal/untaggedsource/source.go", "internal/taggedsource/source.go"} {
				if !slices.ContainsFunc(index.Inputs, func(input register.Input) bool { return input.Path == path }) {
					t.Fatalf("missing original input %s: %+v", path, index.Inputs)
				}
			}
			if len(index.Roots) != 1 || index.Roots[0].Root != root || !slices.Contains(index.Roots[0].Packages, root) {
				t.Fatalf("selected original root = %+v", index.Roots)
			}
			if err := index.Verify(module, list, selection); err != nil {
				t.Fatal(err)
			}
		})
	}
}
