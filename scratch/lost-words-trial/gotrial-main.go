package main

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func para(root *crdt.YXmlFragment, t *crdt.Transaction, at int, words string) {
	e, x := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	root.Insert(t, at, e)
	e.Insert(t, 0, x)
	x.Insert(t, 0, words, nil)
}

func textOf(doc *crdt.Doc, at int) *crdt.YXmlText {
	return doc.GetXmlFragment("prosemirror").Children()[at].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

// named prints the letters of the page (client 7) that an update's delete set names.
func named(what string, update []byte) {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	must(err)
	out := "none"
	for clock := uint64(0); clock < 7; clock++ {
		if ids.Deletes.Has(7, clock) {
			if out == "none" {
				out = ""
			}
			out += string("wooden "[clock])
		}
	}
	fmt.Printf("%-62s names of the page's letters: %q\n", what, out)
}

func copyOf(from *crdt.Doc, client crdt.ClientID) *crdt.Doc {
	doc := crdt.New(crdt.WithClientID(client))
	must(crdt.ApplyUpdateV1(doc, crdt.EncodeStateAsUpdateV1(from, nil), nil))
	return doc
}

func edit(doc *crdt.Doc, run func(t *crdt.Transaction)) (update []byte) {
	stop := doc.OnUpdate(func(u []byte, _ any) { update = append([]byte(nil), u...) })
	doc.Transact(run)
	stop()
	return update
}

func apply(doc *crdt.Doc, update []byte) (recorded []byte) {
	stop := doc.OnUpdate(func(u []byte, _ any) { recorded = append([]byte(nil), u...) })
	must(crdt.ApplyUpdateV1(doc, update, "apply"))
	stop()
	return recorded
}

func main() {
	live := crdt.New(crdt.WithClientID(1))
	root := live.GetXmlFragment("prosemirror")
	live.Transact(func(t *crdt.Transaction) { para(root, t, 0, "one"); para(root, t, 1, "the red fox"); para(root, t, 2, "three") })
	page := copyOf(live, 7)
	fork := copyOf(live, 9) // the copy the edit is made on
	blocks, last, begin, mine := fork.GetXmlFragment("prosemirror"), textOf(fork, 2), textOf(fork, 0), textOf(page, 1)
	gone := func(t *crdt.Transaction) { blocks.Delete(t, 1, 1) }
	word := edit(page, func(t *crdt.Transaction) { mine.Insert(t, 8, "wooden ", nil) })
	apply(live, word) // the word reaches the server between the last check and the publish
	first := edit(fork, func(t *crdt.Transaction) { last.Insert(t, 0, "The very ", nil) })
	own := edit(fork, gone)
	third := edit(fork, func(t *crdt.Transaction) { begin.Delete(t, 0, 2) })
	named("the edit's own update", own)
	other := copyOf(live, 11)
	named("what the open document records of it (sent today)", apply(copyOf(live, 12), own))
	joined, err := crdt.MergeUpdatesV1(first, own, third)
	must(err)
	named("three stored rows joined", joined)
	named("what another process records of them (sent today)", apply(other, joined))
	late := apply(fork, word) // the word reaches a document that no longer has the paragraph
	named("the record of a word that comes after the edit", late)
	all, err := crdt.MergeUpdatesV1(first, own, third, late)
	must(err)
	named("the rows joined with that record", all)
	named("a whole state (compaction), once the word is in", crdt.EncodeStateAsUpdateV1(fork, nil))
}
