package websearch

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestAProviderIsOneFileAndOneRegistration holds the registry to what a new search provider
// costs: the file fake_kind_test.go holds the provider and one Register call, and nothing else in
// the package names it, yet the build holds it, New builds it and a search reaches it. The
// control is a kind no file registers, which New refuses and which names the kinds it holds.
func TestAProviderIsOneFileAndOneRegistration(t *testing.T) {
	t.Parallel()
	kinds := Kinds()
	for _, kind := range []string{"ceramic", "fake", "model", "parallel"} {
		if !slices.Contains(kinds, kind) {
			t.Errorf("the kinds are %v, want one of them %s", kinds, kind)
		}
	}
	if !slices.IsSorted(kinds) {
		t.Errorf("the kinds are %v, want them in order", kinds)
	}
	provider, err := New(Config{Kind: " fake ", Endpoint: "https://search.example"})
	if err != nil {
		t.Fatalf("build the registered kind: %v", err)
	}
	found, err := provider.Search(t.Context(), "astrolabe altitude")
	if err != nil || len(found) != 1 || found[0].URL != "https://search.example" || found[0].Text != "astrolabe altitude" {
		t.Fatalf("the registered kind searched %+v, %v", found, err)
	}

	_, err = New(Config{Kind: "no-such-service"})
	if !errors.Is(err, ErrNoKind) {
		t.Fatalf("a kind no file registers = %v, want ErrNoKind", err)
	}
	for _, kind := range kinds {
		if !strings.Contains(err.Error(), kind) {
			t.Errorf("the refusal %q does not name the kind %s", err, kind)
		}
	}
}

// TestAProviderNeedsWhatItReads holds each provider to the configuration it cannot work without,
// so a server with half a configuration refuses at start rather than at the person's first
// search.
func TestAProviderNeedsWhatItReads(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"parallel", "ceramic"} {
		if _, err := New(Config{Kind: kind}); err == nil {
			t.Errorf("the %s provider was built with no key", kind)
		}
	}
	if _, err := New(Config{Kind: "model"}); err == nil {
		t.Error("the model provider was built with no model group")
	}
}
