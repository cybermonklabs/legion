package docs

import (
	"encoding/json"
	"testing"
)

func planUsesIndex(t *testing.T, planJSON json.RawMessage, index string) bool {
	t.Helper()
	var node struct {
		IndexName string            `json:"Index Name"`
		Plans     []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.IndexName == index {
		return true
	}
	for _, child := range node.Plans {
		if planUsesIndex(t, child, index) {
			return true
		}
	}
	return false
}
