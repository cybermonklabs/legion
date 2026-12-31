package model

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

var nodeChangedFixturePath = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events", "node-changed.json")

func nodeChangedForm() NodeChangedEventPayload {
	return NodeChangedEventPayload{Nodes: []ChangedNode{
		{
			Address: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10", Kind: "requirement",
			Text: "Writes keep their order.", Under: "dispatch://ACME-1/message/5a660655-04ad-4ce0-8a9b-93dd03c412b7",
			StateAfter: "proposed", Act: NodeActProposed, Author: Actor{Kind: "session", ID: "ses_architect01", Proven: true},
		},
		{
			Address: "dispatch://check/7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d", Kind: "check",
			Text: "Two writes read back in order.", TextCut: true, Under: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10",
			StateBefore: new("proposed"), StateAfter: "proposed", Act: NodeActEdited, Author: Actor{Kind: "user", ID: "alice"},
			Fields: map[string]string{"surface": "api"}, FieldsCut: true, Serves: []string{"dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10"},
		},
		{
			Address: "dispatch://ACME-1/ask/6f1d2c3b-4a5e-4f60-8b7c-1d2e3f4a5b6c", Kind: "ask",
			Text: "Should writes keep their order?", Under: "dispatch://ACME-1",
			StateBefore: new("live"), StateAfter: "live", Act: NodeActMoved, Author: Actor{Kind: "session", ID: "ses_architect01", Proven: true},
		},
		{
			Address: "dispatch://supersession/9e8d7c6b-5a4f-4e3d-8c2b-1a0f9e8d7c6b", Kind: "supersession",
			Under:       "dispatch://ACME-1/ask/6f1d2c3b-4a5e-4f60-8b7c-1d2e3f4a5b6c",
			StateBefore: new("proposed"), StateAfter: "settled", Act: NodeActAccepted, Author: Actor{Kind: "session", ID: "ses_architect01", Proven: true},
			Fields: map[string]string{"of": "answer"},
		},
		{
			Address: "dispatch://check/2f4e6a8c-1b3d-4c5e-8f70-9a1b2c3d4e5f", Kind: "check",
			Text: "Three writes read back in order.", Under: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10",
			StateBefore: new("proposed"), StateAfter: "settled", Act: NodeActRejected, Author: Actor{Kind: "user", ID: "alice"},
			Fields: map[string]string{"surface": "api"},
			Accepted: &AcceptedVersion{
				Text: "Two writes read back in order.", TextCut: true, Under: "dispatch://ACME-1/ask/6f1d2c3b-4a5e-4f60-8b7c-1d2e3f4a5b6c",
				Fields: map[string]string{"surface": ""}, FieldsCut: true, Serves: []string{"dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10"},
			},
			ChangeAuthor: &Actor{Kind: "session", ID: "ses_architect01", Proven: true},
		},
	}, ByPerson: true}
}

// The payload of node.changed as Go writes it is the shared fixture the contracts read with their
// schema of it (dispatch-api-payloads.test.ts), so the two cannot drift apart.
func TestNodeChangedEventPayloadGolden(t *testing.T) {
	encoded, err := json.MarshalIndent(nodeChangedForm(), "", "  ")
	if err != nil {
		t.Fatalf("marshal the payload: %v", err)
	}
	encoded = append(encoded, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(nodeChangedFixturePath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", nodeChangedFixturePath, err)
		}
		return
	}
	want, err := os.ReadFile(nodeChangedFixturePath)
	if err != nil {
		t.Fatalf("read %s (run with UPDATE_GOLDEN=1 to write it): %v", nodeChangedFixturePath, err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%s is not what the payload writes (run with UPDATE_GOLDEN=1 to write it)\n got: %s\nwant: %s", nodeChangedFixturePath, encoded, want)
	}
}
