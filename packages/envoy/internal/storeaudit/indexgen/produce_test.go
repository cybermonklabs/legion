package main

import (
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
