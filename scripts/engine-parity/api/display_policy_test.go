//go:build engineparity

package pmdoc

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// TestEngineParityDisplayPolicies holds the run's display reads (DISPLAY_POLICIES in
// engine.ts, as JSON in ENGINE_PARITY_DISPLAY_POLICIES) to the server's own options for each mode
// (displayPolicy), so a stage-1 display read is the read the server makes.
func TestEngineParityDisplayPolicies(t *testing.T) {
	path := os.Getenv("ENGINE_PARITY_DISPLAY_POLICIES")
	if path == "" {
		t.Skip("display-policies.test.sh supplies the run's display policies")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var run map[string]mdengine.ReadPolicy
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]DisplayMode{
		"display_latest":  DisplayLatest,
		"display_version": DisplayVersion,
		"display_body":    DisplayBody,
	} {
		if got, want := run[name], displayPolicy(mode); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the run reads with %+v, the server with %+v", name, got, want)
		}
	}
}
