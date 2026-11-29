package pmdoc

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ReadInView reads, inside a document's apply check, the tree ReadForRendering reads once the
// apply has finished: the check runs under the document's write lock, where ReadForRendering's
// ToDelta would deadlock, and the view's reads see the texts the apply has just edited. The apply
// runs on a goroutine of its own and the test waits for it through the shared wait
// (testwait.Receive), so a read that deadlocks fails the test by name rather than hanging it.
func TestReadInViewReadsWhatTheRemoteApplyLeavesInsideTheApplyCheck(t *testing.T) {
	t.Parallel()
	tree, err := Parse("first paragraph\n\nsecond paragraph\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	base, _ := writeTree(t, tree, crdt.WithClientID(1))
	state := crdt.EncodeStateAsUpdateV1(base, nil)

	// The edit is another client's, typed into both paragraphs' texts as a browser types: plain
	// text at the end of the first, and text under a mark at the start of the second.
	writer := crdt.New(crdt.WithClientID(2))
	if err := crdt.ApplyUpdateV1(writer, state, nil); err != nil {
		t.Fatalf("the writer refused the document: %v", err)
	}
	written := writer.GetXmlFragment("prosemirror")
	first, second := paragraphText(t, written, 0), paragraphText(t, written, 1)
	since := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) {
		first.Insert(txn, first.Len(), " edited", nil)
		second.Insert(txn, 0, "strongly ", crdt.Attributes{"strong": map[string]any{}})
	})
	edit := crdt.EncodeStateAsUpdateV1(writer, since)

	// The reader resolves its fragment's handle before the check, since a view resolves no name,
	// and sets the check once it holds the document, so only the edit is checked.
	reader := crdt.New(crdt.WithClientID(3))
	if err := crdt.ApplyUpdateV1(reader, state, nil); err != nil {
		t.Fatalf("the reader refused the document: %v", err)
	}
	frag := reader.GetXmlFragment("prosemirror")
	unedited, err := ReadForRendering(frag)
	if err != nil {
		t.Fatalf("read the document before the edit: %v", err)
	}
	beforeDump := readerDump(unedited)
	// The check renders each tree it reads and drops it, as ReadInView's caller must, and keeps
	// what it read; the apply's return orders these writes before the test reads them.
	var inView []string
	var inViewErr error
	reader.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		read, err := ReadInView(view, frag)
		if err != nil {
			inViewErr = err
			return nil
		}
		inView = append(inView, readerDump(read))
		return nil
	})
	applied := make(chan error, 1)
	go func() { applied <- crdt.ApplyUpdateV1(reader, edit, nil) }()
	if err := testwait.Receive(t, "the remote apply whose check reads the fragment through ReadInView", applied); err != nil {
		t.Fatalf("the reader refused the edit: %v", err)
	}
	if inViewErr != nil {
		t.Fatalf("ReadInView in the apply check: %v", inViewErr)
	}
	if len(inView) != 1 {
		t.Fatalf("the apply check ran %d times, want once, on the edit", len(inView))
	}

	settled, err := ReadForRendering(frag)
	if err != nil {
		t.Fatalf("read the document once the apply has finished: %v", err)
	}
	want := readerDump(settled)
	if !strings.Contains(want, "first paragraph edited") || !strings.Contains(want, "strongly ") || want == beforeDump {
		t.Fatalf("the edit did not land in the document the apply left:\n%s", want)
	}
	if inView[0] != want {
		t.Fatalf("ReadInView in the apply check read:\n%s\nReadForRendering once the apply finished read:\n%s", inView[0], want)
	}
}

// paragraphText is the text of the paragraph at index in frag, a document Update wrote, whose
// paragraphs each hold one Y text.
func paragraphText(t *testing.T, frag *crdt.YXmlFragment, index int) *crdt.YXmlText {
	t.Helper()
	paragraph, ok := frag.Children()[index].(*crdt.YXmlElement)
	if !ok || paragraph.NodeName != "paragraph" {
		t.Fatalf("the document's block %d is %#v, want a paragraph", index, frag.Children()[index])
	}
	text, ok := paragraph.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatalf("paragraph %d holds %#v, want its text", index, paragraph.Children()[0])
	}
	return text
}
