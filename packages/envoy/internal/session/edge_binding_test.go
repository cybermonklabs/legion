package session

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

// A session's binding to the agent token that registered it through an edge listener is the
// record's own (edge_binding.go): DecodeEntry reads its three keys into the entry, not into the keys
// this build does not know, and encodeSessionEntry writes them back as read, so every write that
// carries the entry it read carries the binding, and one that clears it leaves no key behind.
func TestAnEdgeBoundEntryKeepsItsBindingThroughDecodeAndEncode(t *testing.T) {
	stored := []byte(`{"session_id":"ses_bound","machine_id":"example-shared","updated_at":1700000000000,"projects":["PSEEN"],` +
		`"edge_token":"tok-bound","edge_owner":"ada","edge_checked_at":1700000001234,"later_key":"kept"}`)
	entry, err := DecodeEntry("ses_bound", stored)
	if err != nil {
		t.Fatalf("decode the bound record: %v", err)
	}
	want := EdgeBinding{Token: "tok-bound", Owner: "ada", CheckedAt: 1700000001234}
	if got := entry.Edge(); got != want {
		t.Fatalf("the decoded record's binding is %+v, want %+v", got, want)
	}
	if unknown := slices.Sorted(maps.Keys(entry.unknown)); !slices.Equal(unknown, []string{"later_key"}) {
		t.Fatalf("the decoded record keeps %v as keys this build does not know, want only later_key: the binding's keys are the entry's own", unknown)
	}

	encoded, err := encodeSessionEntry(entry)
	if err != nil {
		t.Fatalf("encode the bound record: %v", err)
	}
	var written map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &written); err != nil {
		t.Fatalf("read the encoded record %s: %v", encoded, err)
	}
	for key, value := range map[string]string{"edge_token": `"tok-bound"`, "edge_owner": `"ada"`, "edge_checked_at": `1700000001234`, "later_key": `"kept"`} {
		if string(written[key]) != value {
			t.Errorf("the encoded record writes %s as %s, want %s: %s", key, written[key], value, encoded)
		}
	}
	again, err := DecodeEntry("ses_bound", encoded)
	if err != nil {
		t.Fatalf("decode the record written back: %v", err)
	}
	if got := again.Edge(); got != want {
		t.Fatalf("the record written back reads its binding as %+v, want %+v", got, want)
	}

	entry.SetEdge(EdgeBinding{})
	cleared, err := encodeSessionEntry(entry)
	if err != nil {
		t.Fatalf("encode the record with its binding cleared: %v", err)
	}
	written = nil
	if err := json.Unmarshal(cleared, &written); err != nil {
		t.Fatalf("read the cleared record %s: %v", cleared, err)
	}
	for _, key := range []string{"edge_token", "edge_owner", "edge_checked_at"} {
		if _, kept := written[key]; kept {
			t.Errorf("the record written with its binding cleared still writes %s: %s", key, cleared)
		}
	}
	if string(written["later_key"]) != `"kept"` {
		t.Errorf("the record written with its binding cleared lost the key this build does not know: %s", cleared)
	}
}
