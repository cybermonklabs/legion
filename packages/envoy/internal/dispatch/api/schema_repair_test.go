//go:build testhooks

package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// loadStoredDocument is the document artifactID's stored history decodes to.
func loadStoredDocument(t *testing.T, database *store.Store, artifactID string) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load stored document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode stored document: %v", err)
	}
	return doc
}

// appendStringEmbed persists an embed holding a string at the start of the document's first text,
// the text of its paragraph "before": an embed the reader takes as that string's text, so the tree
// stays inside the schema.
func appendStringEmbed(ctx context.Context, database *store.Store, artifactID string) error {
	return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		text := crafted.FirstText(fragment)
		if text == nil {
			return errors.New("document holds no paragraph text to embed into")
		}
		text.InsertEmbed(transaction, 0, "embedded ", nil)
		return nil
	})
}

// appendDeepChain persists, as the document's first block, the chain crafted.WriteDeepChain
// writes with its text textLevel levels below the document.
func appendDeepChain(textLevel int) func(context.Context, *store.Store, string) error {
	return func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			crafted.WriteDeepChain(transaction, fragment, textLevel, "deep")
			return nil
		})
	}
}

// storedBlockID is the block id of the first top-level block of artifactID's stored document that
// carries one: the paragraph "before" the document was created with.
func storedBlockID(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	for _, child := range loadStoredDocument(t, database, artifactID).GetXmlFragment("prosemirror").Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			if id, ok := element.GetAttribute(pmdoc.BlockIDAttr); ok && id != "" {
				return id
			}
		}
	}
	t.Fatal("stored document holds no block with an id")
	return ""
}

// outsideSchemaRefusal is every refusal of a stored tree outside the schema: the schema refusal
// that names what is wrong, then what the repair, a replacement from markdown, discards and that a
// person decides it.
func outsideSchemaRefusal(refusal string) string {
	return "document is outside the Proof schema: outside Proof schema: " + refusal + ". A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document"
}

// createCorruptedDocument creates a document holding "before" and gives it corrupt's stored tree,
// written while no room holds the document.
func createCorruptedDocument(t *testing.T, handler http.Handler, database *store.Store, deps Deps, issueKey, name string, corrupt func(context.Context, *store.Store, string) error) model.Artifact {
	t.Helper()
	artifact := createBeforeDocument(t, handler, issueKey, name)
	corruptDocument(t, database, deps, artifact.ID, corrupt)
	return artifact
}

// createBeforeDocument creates a document holding "before", for a test that writes to it (an
// anchored comment, say) before corruptDocument gives it a stored tree outside the schema.
func createBeforeDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document %q: status=%d body=%s", name, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

// corruptDocument gives the document corrupt's stored tree, written while no room holds the
// document, as a crafted client or an older server could have left it.
func corruptDocument(t *testing.T, database *store.Store, deps Deps, artifactID string, corrupt func(context.Context, *store.Store, string) error) {
	t.Helper()
	if err := deps.Docs.(*docs.Service).Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict document before crafted update: %v", err)
	}
	if err := corrupt(context.Background(), database, artifactID); err != nil {
		t.Fatal(err)
	}
}

// createAnchoredComment comments on the document's "before" and returns the comment.
func createAnchoredComment(t *testing.T, handler http.Handler, issueKey, artifactID, body string) model.Comment {
	t.Helper()
	return createThreadComment(t, handler, issueKey, map[string]any{
		"body": body, "anchor": map[string]any{"artifact": artifactID, "quote": "before"},
	}, "alice")
}
