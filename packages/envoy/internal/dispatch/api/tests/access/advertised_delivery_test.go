//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func TestASessionTakesTheDeliveryModesOfTheSharedCases(t *testing.T) {
	t.Parallel()
	const path = "../../../../../../contracts/fixtures/session-delivery-modes.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the shared cases of delivery modes: %v", err)
	}
	var fixture struct {
		Description string `json:"description"`
		Cases       []struct {
			Name    string          `json:"name"`
			Session envoy.Session   `json:"session"`
			Takes   map[string]bool `json:"takes"`
		} `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatalf("%s holds no case, so it says nothing about the modes a session takes", path)
	}
	for _, judged := range fixture.Cases {
		takes := map[string]bool{}
		for _, mode := range []string{"aside", "btw", "steer"} {
			takes[mode] = access.AdvertisesDelivery(judged.Session, mode)
		}
		if !maps.Equal(takes, judged.Takes) {
			t.Errorf("%s: takes %v, want %v", judged.Name, takes, judged.Takes)
		}
	}
}
