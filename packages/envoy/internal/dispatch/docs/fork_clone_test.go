package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Shared write fixtures exercise the stored and speculative read-point paths.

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

// forkPoint is live, the room document resident for room, forked for a write whose items client
// authors (warmFork, rebuildFork): live cloned inside one live-document read (ApplyView.Clone) at
// an exact commit position, with that position and what the room knows of the state it cloned
// (atPoint, pointRead), whose mark it completes with whether the room held a pending delete
// range there (forkReadMark.noPendingDeletes), read on the private fork itself once it is made:
// the fork carries the room's pending queue, so that read takes no lock of the room's. The drain,
// what it delivers and what it arms are the read point's.
//
// The clone is the document a decode of the room's state builds - byte for byte in its encoding,
// its state vector and its delete set (ApplyView.Clone), since nothing encodes or decodes the
// state - and is built with the options that decode uses (forkOptions), so the two cannot drift.
//
// at, when it is not nil, is the point the room must still stand at (rebuildFork): a read that
// finds the room at another point copies nothing and answers errForkReleased. The caller holds no
// state lock and is not inside a Yjs transaction on live.
func (s *Service) forkPoint(room string, live *crdt.Doc, client crdt.ClientID, at *roomPoint) (*crdt.Doc, roomPoint, pointRead, error) {
	var fork *crdt.Doc
	point, read, settles, err := s.atPoint(room, live, func(point roomPoint, view *crdt.ApplyView) {
		if at != nil && *at != point {
			return
		}
		if hook := s.commitHooks.afterForkPointPosition.Load(); hook != nil {
			(*hook)(room)
		}
		fork = view.Clone(forkOptions(client)...)
	})
	if settles {
		s.scheduleSettle(room)
	}
	switch {
	case err != nil:
		return nil, roomPoint{}, pointRead{}, err
	case at != nil && *at != point:
		return nil, roomPoint{}, pointRead{}, errForkReleased
	}
	read.mark.noPendingDeletes = fork.PendingStats().DeleteRanges == 0
	return fork, point, read, nil
}
