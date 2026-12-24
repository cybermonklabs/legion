package natsgrant_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestAnEdgeWritesNoOwedWakeRecordAndTheGoldenItsHubUserCopiesSaysSo(t *testing.T) {
	t.Parallel()
	const owed = "$KV.legion_agents.wake.>"
	edge, err := natsgrant.Edge("m", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(edge.PublishDeny, owed) {
		t.Errorf("the edge's publish deny %q holds no %s, so an edge can write an owed-wake record a shared listener publishes", edge.PublishDeny, owed)
	}
	if listener := natsgrant.Listener("m"); slices.Contains(listener.PublishDeny, owed) {
		t.Errorf("the listener's publish deny %q holds %s, the owed-wake records it writes", listener.PublishDeny, owed)
	}
	raw, err := os.ReadFile("testdata/edge.golden.json")
	if err != nil {
		t.Fatalf("read the edge golden: %v", err)
	}
	var golden struct {
		Publish     []string `json:"publish"`
		Subscribe   []string `json:"subscribe"`
		PublishDeny []string `json:"publish_deny"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the edge golden: %v", err)
	}
	if !slices.Equal(golden.Publish, edge.Publish) || !slices.Equal(golden.Subscribe, edge.Subscribe) || !slices.Equal(golden.PublishDeny, edge.PublishDeny) {
		t.Errorf("testdata/edge.golden.json differs from natsgrant.Edge(\"m\", [PRIV]):\ngolden deny %q, grant deny %q\ngolden publish %q\ngrant publish %q",
			golden.PublishDeny, edge.PublishDeny, golden.Publish, edge.Publish)
	}
}
