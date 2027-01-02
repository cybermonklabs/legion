//go:build testhooks

package docs

import (
	"bytes"
	"errors"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestMoveProjectionKeepsBothAuthorsAcrossTwoCopies(t *testing.T) {
	t.Parallel()
	for _, typingFirst := range []bool{false, true} {
		name := "moves first"
		if typingFirst {
			name = "typing first"
		}
		t.Run(name, func(t *testing.T) {
			seed := crdt.New(crdt.WithClientID(1), crdt.WithGC(false), crdt.WithFormatCleanup(false))
			t.Cleanup(seed.Destroy)
			root := seed.GetXmlFragment("prosemirror")
			seed.Transact(func(txn *crdt.Transaction) {
				putProjectionParagraph(txn, root, 0, "moved", "ab")
				putProjectionParagraph(txn, root, 1, "next", "untouched")
			})
			checkpoint := crdt.EncodeStateAsUpdateV1(seed, nil)
			mover, moverRoot := openProjectionReplica(t, checkpoint, 5, false)
			moveOne, first := copyProjectionParagraph(t, mover, moverRoot, 0, 1)
			moveTwo, second := copyProjectionParagraph(t, mover, moverRoot, 1, 0)

			edit := func(client crdt.ClientID) []byte {
				doc, root := openProjectionReplica(t, checkpoint, client, false)
				return updateProjectionReplica(t, doc, func(txn *crdt.Transaction) {
					projectionParagraphText(root, 0).Insert(txn, 1, "🪡", crdt.Attributes{"bold": true})
				})
			}
			one, two := edit(2), edit(3)
			live, liveRoot := openProjectionReplica(t, checkpoint, 8, true)
			shadow, err := loadMoveShadow(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { shadow.doc.Destroy() })
			var correspondence moveCorrespondence
			var committed [][]byte
			accept := func(raw []byte, move *moveRecord) {
				t.Helper()
				p, err := projectMoveFrame(live, shadow, correspondence, raw, move)
				if err != nil {
					t.Fatal(err)
				}
				if err := crdt.ApplyUpdateV1(live, p.Update, nil); err != nil {
					t.Fatal(err)
				}
				committed = append(committed, p.Update)
				shadow.doc.Destroy()
				shadow, correspondence = p.Shadow, p.Correspondence
			}
			if typingFirst {
				accept(one, nil)
				accept(two, nil)
			}
			accept(moveOne, &first)
			accept(moveTwo, &second)
			archived, err := loadMoveShadow(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range committed {
				if err := archived.apply(row); err != nil {
					archived.doc.Destroy()
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(archived.doc.StateVector(), shadow.doc.StateVector()) ||
				!sameMoveIDs(crdt.DeleteSetFromDoc(archived.doc), crdt.DeleteSetFromDoc(shadow.doc)) ||
				archived.root.ToXML() != shadow.root.ToXML() {
				archived.doc.Destroy()
				t.Fatal("replaying the combined durable rows changed the archive")
			}
			shadow.doc.Destroy()
			shadow = archived
			if !typingFirst {
				accept(two, nil)
				accept(one, nil)
			}
			before := live.StateVector()
			accept(moveOne, &first)
			accept(one, nil)
			if !reflect.DeepEqual(live.StateVector(), before) {
				t.Fatalf("retry added clocks: before %v, after %v", before, live.StateVector())
			}
			if got := projectionParagraphText(liveRoot, 0).ToString(); got != "a🪡🪡b" {
				t.Fatalf("moved text %q, want both authors' needles once", got)
			}
			want := []crdt.Delta{
				{Op: crdt.DeltaOpInsert, Insert: "a"},
				{Op: crdt.DeltaOpInsert, Insert: "🪡🪡", Attributes: crdt.Attributes{"bold": true}},
				{Op: crdt.DeltaOpInsert, Insert: "b"},
			}
			if got := projectionParagraphText(liveRoot, 0).ToDelta(); !reflect.DeepEqual(got, want) {
				t.Fatalf("moved marks %+v, want %+v", got, want)
			}
			got := captureProjectionParagraph(t, liveRoot, 0)
			if got.BlockID != "moved" || got.Owner != second.Destination[0].Owner ||
				captureProjectionParagraph(t, liveRoot, 1).BlockID != "next" {
				t.Fatalf("move changed the block identities or order: %+v", got)
			}
		})
	}
}

func TestMoveProjectionCreatesMissingTextSlot(t *testing.T) {
	t.Parallel()
	for _, typingFirst := range []bool{false, true} {
		name := "moves first"
		if typingFirst {
			name = "typing first"
		}
		t.Run(name, func(t *testing.T) {
			seed := crdt.New(crdt.WithClientID(1), crdt.WithGC(false))
			t.Cleanup(seed.Destroy)
			root := seed.GetXmlFragment("prosemirror")
			seed.Transact(func(txn *crdt.Transaction) {
				putProjectionParagraph(txn, root, 0, "empty", "")
				putProjectionParagraph(txn, root, 1, "next", "untouched")
			})
			checkpoint := crdt.EncodeStateAsUpdateV1(seed, nil)
			mover, moverRoot := openProjectionReplica(t, checkpoint, 5, false)
			moveOne, first := copyProjectionParagraph(t, mover, moverRoot, 0, 1)
			moveTwo, second := copyProjectionParagraph(t, mover, moverRoot, 1, 0)
			if len(first.Source[0].TextSlots) != 0 || len(second.Destination[0].TextSlots) != 0 {
				t.Fatal("fixture move unexpectedly captured an XML text owner")
			}
			typist, typistRoot := openProjectionReplica(t, checkpoint, 2, false)
			text := crdt.NewYXmlText()
			typing := updateProjectionReplica(t, typist, func(txn *crdt.Transaction) {
				typistRoot.Children()[0].(*crdt.YXmlElement).InsertText(txn, 0, text)
				text.Insert(txn, 0, "needle", nil)
			})
			tail := updateProjectionReplica(t, typist, func(txn *crdt.Transaction) {
				text.Insert(txn, 6, "s", nil)
			})
			erase := updateProjectionReplica(t, typist, func(txn *crdt.Transaction) {
				text.Delete(txn, 6, 1)
			})
			live, liveRoot := openProjectionReplica(t, checkpoint, 8, true)
			shadow, err := loadMoveShadow(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { shadow.doc.Destroy() })
			var correspondence moveCorrespondence
			accept := func(raw []byte, move *moveRecord) {
				t.Helper()
				p, err := projectMoveFrame(live, shadow, correspondence, raw, move)
				if err != nil {
					t.Fatal(err)
				}
				if err := crdt.ApplyUpdateV1(live, p.Update, nil); err != nil {
					t.Fatal(err)
				}
				shadow.doc.Destroy()
				shadow, correspondence = p.Shadow, p.Correspondence
			}
			if typingFirst {
				accept(typing, nil)
			}
			accept(moveOne, &first)
			accept(moveTwo, &second)
			if !typingFirst {
				p, err := projectMoveFrame(live, shadow, correspondence, tail, nil)
				if p.Shadow != nil {
					p.Shadow.doc.Destroy()
				}
				if !errors.Is(err, errMovePrerequisite) {
					t.Fatalf("dependent text without its original owner frame returned %v", err)
				}
				accept(typing, nil)
			}
			accept(tail, nil)
			if got := projectionParagraphText(liveRoot, 0).ToString(); got != "needles" {
				t.Fatalf("dependent typing = %q, want needles", got)
			}
			accept(erase, nil)
			accept(typing, nil)
			accept(tail, nil)
			accept(erase, nil)
			element := liveRoot.Children()[0].(*crdt.YXmlElement)
			if len(element.Children()) != 1 || projectionChildID(t, liveRoot, 0) != second.Destination[0].Owner {
				t.Fatal("first typing or retry changed the destination element or created an additional text owner")
			}
			if got := projectionParagraphText(liveRoot, 0).ToString(); got != "needle" {
				t.Fatalf("explicit delete and retries left %q, want needle", got)
			}
		})
	}
}

func TestMoveProjectionClassifiesCollectedStateTransfer(t *testing.T) {
	t.Parallel()
	seed := crdt.New(crdt.WithClientID(1), crdt.WithGC(false))
	t.Cleanup(seed.Destroy)
	root := seed.GetXmlFragment("prosemirror")
	seed.Transact(func(txn *crdt.Transaction) {
		putProjectionParagraph(txn, root, 0, "moved", "ab")
		putProjectionParagraph(txn, root, 1, "next", "cd")
	})
	checkpoint := crdt.EncodeStateAsUpdateV1(seed, nil)
	mover, moverRoot := openProjectionReplica(t, checkpoint, 5, false)
	rawMove, move := copyProjectionParagraph(t, mover, moverRoot, 0, 1)
	live, _ := openProjectionReplica(t, checkpoint, 8, true)
	shadow, err := loadMoveShadow(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(shadow.doc.Destroy)
	accepted, err := projectMoveFrame(live, shadow, moveCorrespondence{}, rawMove, &move)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(accepted.Shadow.doc.Destroy)
	if err := crdt.ApplyUpdateV1(live, accepted.Update, nil); err != nil {
		t.Fatal(err)
	}
	head := live.StateVector()
	for _, tc := range []struct {
		name       string
		owner      int
		moveBefore bool
		moveAfter  bool
		dropped    bool
	}{
		{name: "typed then deleted under live text owner", owner: 0, moveBefore: true},
		{name: "collected a temporary subtree before seeing the move", owner: -1},
		{name: "move collected unreplayed typing", owner: 0, moveAfter: true, dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer, peerRoot := openProjectionReplica(t, checkpoint, 9, true)
			if tc.moveBefore {
				if err := crdt.ApplyUpdateV1(peer, rawMove, nil); err != nil {
					t.Fatal(err)
				}
			}
			if tc.owner < 0 {
				peer.Transact(func(txn *crdt.Transaction) {
					putProjectionParagraph(txn, peerRoot, 2, "temporary", "xyz")
				})
				peer.Transact(func(txn *crdt.Transaction) { peerRoot.Delete(txn, 2, 1) })
			} else {
				text := projectionParagraphText(peerRoot, tc.owner)
				peer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "xyz", nil) })
				if !tc.moveAfter {
					peer.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, 3) })
				}
			}
			if tc.moveAfter {
				if err := crdt.ApplyUpdateV1(peer, rawMove, nil); err != nil {
					t.Fatal(err)
				}
			}
			if peer.StateVector().Clock(9) < 3 {
				t.Fatal("fixture did not allocate the typed character clocks")
			}
			raw := crdt.EncodeStateAsUpdateV1(peer, head)
			wire, err := crdt.ContentIDsFromUpdateV1(raw)
			if err != nil {
				t.Fatal(err)
			}
			if sawRetirement := wire.Deletes.HasID(crdt.ID(move.Source[0].Owner)); sawRetirement != (tc.moveBefore || tc.moveAfter) {
				t.Fatalf("transfer source-owner deletion = %t, peer saw move = %t", sawRetirement, tc.moveBefore || tc.moveAfter)
			}
			probe, err := loadMoveShadow(crdt.EncodeStateAsUpdateV1(accepted.Shadow.doc, nil))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(probe.doc.Destroy)
			probe.landed = crdt.NewIDSet()
			if err := probe.apply(raw); err != nil {
				t.Fatal(err)
			}
			peerClocks := crdt.NewIDSet()
			peerClocks.Add(9, 0, peer.StateVector().Clock(9))
			if unparented := !crdt.ExcludeIDSet(peerClocks, probe.landed).IsEmpty(); unparented != (tc.owner < 0 || tc.dropped) {
				t.Fatalf("fixture's unparented clocks = %t, want %t", unparented, tc.owner < 0 || tc.dropped)
			}
			projected, err := projectMoveFrameWithKind(live, accepted.Shadow, accepted.Correspondence, raw, nil, moveStateTransfer)
			if projected.Shadow != nil {
				defer projected.Shadow.doc.Destroy()
			}
			if tc.dropped {
				if !errors.Is(err, errMovePrerequisite) {
					t.Fatalf("transfer with collected original typing returned %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(projected.Update, raw) || projected.Shadow.doc.StateVector().Clock(9) != peer.StateVector().Clock(9) {
				t.Fatal("transfer changed bytes or failed to advance the peer's clocks")
			}
			if got := projected.Shadow.root.ToXML(); got != accepted.Shadow.root.ToXML() {
				t.Fatalf("transfer changed visible content to %q", got)
			}
		})
	}
}

func putProjectionParagraph(txn *crdt.Transaction, root *crdt.YXmlFragment, index int, blockID, body string) {
	p := crdt.NewYXmlElement("paragraph")
	root.InsertElement(txn, index, p)
	p.SetAttribute(txn, "blockId", blockID)
	if body == "" {
		return
	}
	text := crdt.NewYXmlText()
	p.InsertText(txn, 0, text)
	text.Insert(txn, 0, body, nil)
}

func projectionParagraphText(root *crdt.YXmlFragment, index int) *crdt.YXmlText {
	return root.Children()[index].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

func openProjectionReplica(t *testing.T, snapshot []byte, client crdt.ClientID, gc bool) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client), crdt.WithGC(gc), crdt.WithFormatCleanup(false))
	t.Cleanup(doc.Destroy)
	root := doc.GetXmlFragment("prosemirror")
	if err := crdt.ApplyUpdateV1(doc, snapshot, nil); err != nil {
		t.Fatal(err)
	}
	return doc, root
}

func updateProjectionReplica(t *testing.T, doc *crdt.Doc, change func(*crdt.Transaction)) []byte {
	t.Helper()
	var raw []byte
	stop := doc.OnUpdate(func(update []byte, _ any) { raw = update })
	defer stop()
	doc.Transact(change)
	if len(raw) == 0 {
		t.Fatal("fixture edit emitted no update")
	}
	return raw
}

func copyProjectionParagraph(t *testing.T, doc *crdt.Doc, root *crdt.YXmlFragment, from, to int) ([]byte, moveRecord) {
	t.Helper()
	source := captureProjectionParagraph(t, root, from)
	var body string
	if len(source.TextSlots) != 0 {
		body = projectionParagraphText(root, from).ToString()
	}
	raw := updateProjectionReplica(t, doc, func(txn *crdt.Transaction) {
		root.Delete(txn, from, 1)
		putProjectionParagraph(txn, root, to, source.BlockID, body)
	})
	return raw, moveRecord{Source: []moveElement{source}, Destination: []moveElement{captureProjectionParagraph(t, root, to)}}
}

func captureProjectionParagraph(t *testing.T, root *crdt.YXmlFragment, index int) moveElement {
	t.Helper()
	p := root.Children()[index].(*crdt.YXmlElement)
	blockID, _ := p.GetAttribute("blockId")
	owner := projectionChildID(t, root, index)
	if p.Len() == 0 {
		return moveElement{BlockID: blockID, Owner: owner, Kind: p.NodeName}
	}
	textOwner := projectionChildID(t, &p.YXmlFragment, 0)
	var runs []moveTextRun
	projectionParagraphText(root, index).EachTextItem(func(item crdt.TextItem) bool {
		if _, ok := item.Content.(*crdt.ContentString); ok && !item.Deleted {
			runs = append(runs, moveTextRun{Start: moveItemID(item.ID), Length: item.Len})
		}
		return true
	})
	return moveElement{BlockID: blockID, Owner: owner, Kind: p.NodeName,
		Children: []moveItemID{textOwner}, TextSlots: []moveTextSlot{{Index: 0, Owner: textOwner, Runs: runs}}}
}

func projectionChildID(t *testing.T, parent *crdt.YXmlFragment, index int) moveItemID {
	t.Helper()
	var held moveItemID
	found := false
	parent.EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if index == 0 {
			held, found = moveItemID(id), true
			return false
		}
		index--
		return true
	})
	if !found {
		t.Fatal("fixture child has no wire owner")
	}
	return held
}
