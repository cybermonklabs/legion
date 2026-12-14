package storetest

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FixtureInstance is the one instance every store Open hands a test with WithCapabilities runs
// as, on every session it opens.
const FixtureInstance = "0f10a000-0000-4000-8000-000000000001"

// Option configures the store Open hands a test.
type Option func(*openSettings)

// openSettings is what Open's options set: the capability keys its store declares, where an option
// declares any (WithCapabilities).
type openSettings struct {
	capabilities []string
	declares     bool
}

// WithCapabilities makes the store Open hands a test declare keys, as a process of a build that
// implements them does: every session the store opens, on every pool it opens or copies from its
// configuration (the rooms' and the other on-demand pools, the server process registry's),
// carries dispatch.instance FixtureInstance and dispatch.capabilities the keys sorted and
// comma-separated (store.WithRuntimeParams). It takes any non-empty keys, built-in or fixture,
// with no list to check them against, and keeps a sorted copy of them.
func WithCapabilities(keys ...string) Option {
	keys = slices.Sorted(slices.Values(keys))
	return func(settings *openSettings) {
		settings.capabilities = keys
		settings.declares = true
	}
}

// storeOptions is the store options settings make: the fixture identity where they declare keys,
// and none otherwise, so a session of such a store carries no dispatch. setting. A key that is empty
// or holds a comma, which the comma-separated list cannot carry, fails t.
func (s openSettings) storeOptions(t testing.TB) []store.OpenOption {
	t.Helper()
	if !s.declares {
		return nil
	}
	for _, key := range s.capabilities {
		if key == "" || strings.Contains(key, ",") {
			t.Fatalf("storetest.WithCapabilities(%q): a key is empty or holds a comma, which dispatch.capabilities' comma-separated list cannot carry", s.capabilities)
		}
	}
	return []store.OpenOption{store.WithRuntimeParams(map[string]string{
		"dispatch.instance":     FixtureInstance,
		"dispatch.capabilities": strings.Join(s.capabilities, ","),
	})}
}
