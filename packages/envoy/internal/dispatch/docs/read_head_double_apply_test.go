package docs

import (
	"maps"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestApplyingACommittedUpdateTwiceOntoAStoredDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	stored := documentOf(t, "First.\n\nSecond.\n\nThird.\n")
	storedState := crdt.EncodeStateAsUpdateV1(stored, nil)

	const edited = "First.\n\n**Second**, edited.\n\nFourth.\n"
	fork := copyOf(t, storedState)
	before := fork.StateVector()
	writeMarkdown(t, fork, edited)
	committed := crdt.EncodeStateAsUpdateV1(fork, before)

	once := copyOf(t, storedState)
	applyCommitted(t, once, committed)
	twice := copyOf(t, storedState)
	applyCommitted(t, twice, committed)
	applyCommitted(t, twice, committed)

	onceRendered, twiceRendered := renderedBy(t, once), renderedBy(t, twice)
	if onceRendered != edited {
		t.Fatalf("one apply of the committed update rendered %q, want %q", onceRendered, edited)
	}
	if twiceRendered != onceRendered {
		t.Errorf("two applies rendered %q, one %q", twiceRendered, onceRendered)
	}
	if onceVector, twiceVector := once.StateVector(), twice.StateVector(); !maps.Equal(onceVector, twiceVector) {
		t.Errorf("two applies leave the state vector %v, one leaves %v", twiceVector, onceVector)
	}

	other := copyOf(t, storedState)
	otherBefore := other.StateVector()
	writeMarkdown(t, other, edited)
	control := copyOf(t, storedState)
	applyCommitted(t, control, committed)
	applyCommitted(t, control, crdt.EncodeStateAsUpdateV1(other, otherBefore))
	if rendered := renderedBy(t, control); rendered == onceRendered {
		t.Errorf("a second client's copy of the same edit rendered %q, the same as one apply of the committed update: this comparison would not catch duplicated content", rendered)
	}
}

func copyOf(t *testing.T, state []byte) *crdt.Doc {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("copy the stored document: %v", err)
	}
	return doc
}

func writeMarkdown(t *testing.T, doc *crdt.Doc, markdown string) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var writeErr error
	doc.Transact(func(txn *crdt.Transaction) { writeErr = pmdoc.Update(txn, fragment, tree) })
	if writeErr != nil {
		t.Fatalf("write %q: %v", markdown, writeErr)
	}
}

func applyCommitted(t *testing.T, doc *crdt.Doc, update []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("apply a committed update: %v", err)
	}
}

func renderedBy(t *testing.T, doc *crdt.Doc) string {
	t.Helper()
	rendered, err := renderDocument(doc)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	return rendered
}

func documentOf(t *testing.T, markdown string) *crdt.Doc {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	doc := newDocumentCopy()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write the document: %v", err)
		}
	})
	return doc
}
