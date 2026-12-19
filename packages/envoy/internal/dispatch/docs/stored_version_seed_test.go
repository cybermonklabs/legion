package docs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newStoredVersionSeedService is a document service on database that settles a document 20 ms
// after its last stored update, shut down when the test ends.
func newStoredVersionSeedService(t *testing.T, database *store.Store) *Service {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return service
}

// corpusDocumentEntry is one document of pmdoc's corpus (pmdoc/testdata/fixtures.json): its
// markdown, and its tree as one Yjs update the browser editor's engine encoded.
type corpusDocumentEntry struct {
	Name     string `json:"name"`
	Markdown string `json:"markdown"`
	Update   []byte `json:"yjs_update_v1_b64"`
}

// corpusDocument is the corpus document named name.
func corpusDocument(t *testing.T, name string) corpusDocumentEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "fixtures.json"))
	if err != nil {
		t.Fatalf("read pmdoc's corpus: %v", err)
	}
	var documents []corpusDocumentEntry
	if err := json.Unmarshal(raw, &documents); err != nil {
		t.Fatalf("decode pmdoc's corpus: %v", err)
	}
	for _, document := range documents {
		if document.Name == name {
			return document
		}
	}
	t.Fatalf("pmdoc's corpus holds no document %q", name)
	return corpusDocumentEntry{}
}

// browserTree is the tree update holds, read as a room reads its document.
func browserTree(t *testing.T, update []byte) *pmdoc.Node {
	t.Helper()
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the browser's update: %v", err)
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the browser's tree: %v", err)
	}
	return tree
}

// storedVersionCount is how many versions artifactID holds.
func storedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return versions
}
