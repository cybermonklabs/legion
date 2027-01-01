//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
)

func TestTheAgentsCatalogueHoldsNoWriteTool(t *testing.T) {
	t.Parallel()
	reads := goingtools.Reads()
	if len(reads) == 0 {
		t.Fatal("read discovery enumerated nothing")
	}
	writes := goingtools.Writes()
	if len(writes) == 0 {
		t.Fatal("the field registry enumerated no write")
	}
	for _, tool := range reads {
		if slices.ContainsFunc(writes, func(write goingtools.Tool) bool { return write.Spec.Name == tool.Spec.Name }) {
			t.Errorf("agent read discovery exposes field write %s", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			if route.Method != http.MethodGet {
				t.Errorf("agent read discovery exposes %s %s", route.Method, route.Pattern)
			}
		}
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unapproved field write reached a person route: %s %s", r.Method, r.URL)
		return nil, nil
	})
	for _, tool := range writes {
		if _, err := candidateReadForTest(t.Context(), doer, tool.Spec.Name, tool.Spec.Example); err == nil {
			t.Errorf("candidate reads accepted %s with its declared example", tool.Spec.Name)
		}
	}
}
