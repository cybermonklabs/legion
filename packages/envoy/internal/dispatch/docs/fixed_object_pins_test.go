package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The two crafted objects are stored as the V1 update's JSON text, {} for the mark on code and
// {"image":"crafted"} for the embed, each after its length, and read back as those objects. The
// lengths and texts are written out by hand from the Yjs V1 form.
func TestCraftedFixedObjectsKeepTheirStoredBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stored, want, refusal string
		corrupt                     func(context.Context, *store.Store, string) error
	}{
		{"strong", "\x06strong\x02{}", `[{"insert":"code","attributes":{"strong":{}}}]`,
			`code block cannot contain mark "strong"`, appendMarkedCodeBlock},
		{"image", "\x13" + `{"image":"crafted"}`, `[{"insert":{"image":"crafted"}},{"insert":"Text"}]`,
			`unsupported yjs text embed map[string]interface {}`, appendTextEmbed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, "Text")
			if err := row.corrupt(context.Background(), service.store, artifactID); err != nil {
				t.Fatal(err)
			}
			loaded, err := NewPgVersioned(service.store).Load(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(loaded.Update, []byte(row.stored)) {
				t.Errorf("the stored update %q does not hold %q", loaded.Update, row.stored)
			}
			doc := crdt.New()
			defer doc.Destroy()
			if err := decodeStoredState(doc, loaded.Update); err != nil {
				t.Fatal(err)
			}
			fragment := doc.GetXmlFragment(fragmentName)
			block, ok := fragment.Children()[0].(*crdt.YXmlElement)
			if !ok {
				t.Fatal("the first stored block is not an element")
			}
			text, ok := block.Children()[0].(*crdt.YXmlText)
			if !ok {
				t.Fatal("the first stored block holds no text")
			}
			type operation struct {
				Insert     any             `json:"insert"`
				Attributes crdt.Attributes `json:"attributes,omitempty"`
			}
			var operations []operation
			for _, delta := range text.ToDelta() {
				operations = append(operations, operation{Insert: delta.Insert, Attributes: delta.Attributes})
			}
			got, err := json.Marshal(operations)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != row.want {
				t.Errorf("stored text = %s, want %s", got, row.want)
			}
			if _, err := pmdoc.Read(fragment); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("stored tree refusal = %v, want %q", err, row.refusal)
			}
		})
	}
}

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
