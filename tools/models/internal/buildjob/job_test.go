package buildjob

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestExhaustiveJobReservesMemoryForTranspileAndTLC(t *testing.T) {
	for _, tc := range []struct {
		heap, memory string
	}{
		// TLC's heap, the 2 GiB server, 256 MiB of TLC overhead, and 1 GiB of headroom.
		{"4G", "7424Mi"},
		// 4097 KiB is just over 4 MiB, so the request must round up, not truncate.
		{"4097K", "3333Mi"},
	} {
		t.Run(tc.heap, func(t *testing.T) {
			model := manifest.Model{
				ID: "fixture", Kind: "quint", Quint: manifest.Quint{Main: "fixture.qnt"},
				Properties: []manifest.Property{{Name: "mutex", Kind: "hold"}},
				Depths: map[string]manifest.Depth{"deep": {
					Exhaustive: &manifest.Search{Workers: json.Number("2"), Heap: tc.heap},
				}},
			}
			job := Manifest(model, 0, Options{Depth: "deep", Stage: "exhaustive"})
			pod := job["spec"].(object)["template"].(object)["spec"].(object)
			resources := pod["containers"].([]object)[0]["resources"].(object)
			for _, key := range []string{"requests", "limits"} {
				if got := resources[key].(map[string]string)["memory"]; got != tc.memory {
					t.Errorf("%s memory = %s, want %s", key, got, tc.memory)
				}
			}
		})
	}
}
