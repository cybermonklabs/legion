package docs

import (
	"encoding/json"
	"testing"
)

// A mark's record is projected into the document's margin with these members, empty replies as [],
// and its size counts every text but the kind, the time and the status: "user:a", "replace" and
// "why?" are 17 bytes.
func TestAMarkRecordKeepsItsMarginMembersAndSize(t *testing.T) {
	t.Parallel()
	plain, err := toPlain(MarkRecord{Kind: "comment", By: "user:a", CreatedAt: "date", Text: "why?", Content: "replace", Status: "open"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"by":"user:a","content":"replace","createdAt":"date","kind":"comment","replies":[],"resolved":false,"status":"open","text":"why?"}`
	if string(encoded) != want {
		t.Errorf("margin projection = %s, want %s", encoded, want)
	}
	if got := marginText(plain); got != 17 {
		t.Errorf("counted margin text = %d, want 17", got)
	}
}
