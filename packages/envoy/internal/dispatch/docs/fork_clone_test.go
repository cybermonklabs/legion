package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// What the write-corpus reads and the read-point tests share for the writes they make on a
// document: a client id of their own, and the two kinds of write a room takes.

// forkWriteClient is the client id the writes below are made under. No corpus document is
// written by it, so a document it is handed to holds nothing of it.
const forkWriteClient crdt.ClientID = 991

// forkWriteKinds are the writes each comparison makes on both forks: a word typed into the
// document's last paragraph, the way a keystroke reaches a text, and a paragraph appended
// through pmdoc.Update, the call a write's own mutate makes (applyLive).
//
// Each is prepared from one of the two forks, which hold the same state, and the write it hands
// back is then made on both: the tree a write writes carries block ids drawn at random
// (appendBlocks), so a write prepared for each fork would compare two different writes. A
// preparation that hands back nothing is a write the document does not take - the corpus holds
// a document with no paragraph to type into.
var forkWriteKinds = []struct {
	what    string
	prepare func(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte
}{
	{"a word typed into its last paragraph", prepareTypedWord},
	{"a paragraph appended", prepareAppendedParagraph},
}

// prepareTypedWord is a word typed at the start of a fork's own last paragraph text.
func prepareTypedWord(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte {
	t.Helper()
	if len(paragraphTexts(from)) == 0 {
		return nil
	}
	return func(t *testing.T, fork *crdt.Doc) []byte {
		t.Helper()
		texts := paragraphTexts(fork)
		target := texts[len(texts)-1]
		return writeUpdate(t, fork, func(txn *crdt.Transaction) { target.Insert(txn, 0, "typed ", nil) })
	}
}

// prepareAppendedParagraph is from's tree with a paragraph appended, written into a fork through
// pmdoc.Update as a write's own mutate writes the tree it wants.
func prepareAppendedParagraph(t *testing.T, from *crdt.Doc) func(*testing.T, *crdt.Doc) []byte {
	t.Helper()
	tree, err := pmdoc.Read(from.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the fork's tree to append to it: %v", err)
	}
	appended := appendBlocks(t, "A paragraph the fork write appended.\n")(tree)
	return func(t *testing.T, fork *crdt.Doc) []byte {
		t.Helper()
		fragment := fork.GetXmlFragment(fragmentName)
		// The write's error is kept for after the transaction: failing inside one would leave
		// the document locked for every read that follows.
		var writeErr error
		update := writeUpdate(t, fork, func(txn *crdt.Transaction) {
			writeErr = pmdoc.Update(txn, fragment, appended)
		})
		if writeErr != nil {
			t.Fatalf("append a paragraph to the fork: %v", writeErr)
		}
		return update
	}
}

// writeUpdate makes one write to fork and returns the update its transaction committed, taken as
// a write's operation takes its own (liveOperation.change).
func writeUpdate(t *testing.T, fork *crdt.Doc, write func(*crdt.Transaction)) []byte {
	t.Helper()
	var update []byte
	unsubscribe := fork.OnUpdate(func(made []byte, _ any) { update = append(update, made...) })
	defer unsubscribe()
	fork.Transact(write)
	if len(update) == 0 {
		t.Fatal("the write on the fork committed no update")
	}
	return update
}

// describeMarkdown names a read point's rendering: a read that holds none stands for no
// rendering alone, and two renderings stand for each other only where they read the same.
func describeMarkdown(markdown *string) string {
	if markdown == nil {
		return "no rendering"
	}
	return fmt.Sprintf("a %d-byte rendering: %q", len(*markdown), *markdown)
}
