package main

import (
	"math/rand/v2"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAPeerNeverTypesIntoAProtectedParagraph(t *testing.T) {
	const protected = "Revision token r0"
	document := crdt.New()
	fragment := document.GetXmlFragment(fragmentName)
	var protectedText, openText *crdt.YXmlText
	document.Transact(func(txn *crdt.Transaction) {
		for index, text := range []string{protected, "A paragraph the peers may type into."} {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, index, paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, text, nil)
			if index == 0 {
				protectedText = run
			} else {
				openText = run
			}
		}
	})

	random := rand.New(rand.NewPCG(1, 2))
	before := openText.ToXML()
	for range 2000 {
		document.Transact(func(txn *crdt.Transaction) { keystroke(txn, fragment, random, []string{protected}) })
	}

	if got := protectedText.ToXML(); got != protected {
		t.Errorf("a peer typed into the protected paragraph: it holds %q, want %q", got, protected)
	}
	if after := openText.ToXML(); after == before {
		t.Errorf("a peer typed into no other paragraph either: the open paragraph still holds %q", after)
	}
}

func TestAProtectedParagraphIsFoundAnywhereInTheTree(t *testing.T) {
	const protected = "Revision token r0"
	document := crdt.New()
	fragment := document.GetXmlFragment(fragmentName)
	const editable = "A paragraph the peers may type into."
	var protectedText, openText *crdt.YXmlText
	document.Transact(func(txn *crdt.Transaction) {
		item := crdt.NewYXmlElement("list_item")
		fragment.InsertElement(txn, 0, item)
		paragraph := crdt.NewYXmlElement("paragraph")
		item.InsertElement(txn, 0, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, protected, nil)
		protectedText = run

		open := crdt.NewYXmlElement("paragraph")
		item.InsertElement(txn, 1, open)
		openText = crdt.NewYXmlText()
		open.InsertText(txn, 0, openText)
		openText.Insert(txn, 0, editable, nil)
	})

	random := rand.New(rand.NewPCG(3, 4))
	for range 2000 {
		document.Transact(func(txn *crdt.Transaction) { keystroke(txn, fragment, random, []string{protected}) })
	}

	if got := protectedText.ToXML(); got != protected {
		t.Errorf("a peer typed into the protected paragraph inside a list item: it holds %q, want %q", got, protected)
	}
	if got := openText.ToXML(); got == editable {
		t.Error("the peer skipped the editable paragraph inside the list item")
	}
}
