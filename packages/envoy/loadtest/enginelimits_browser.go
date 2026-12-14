package main

import (
	"strings"
	"time"

	"github.com/reearth/ygo/crdt"
)

// elRoomHolds waits, at most elSettleMax, until doc, a browser's copy in a room, holds a paragraph
// whose text is text: the room sends its browsers a write once the write is published.
func elRoomHolds(doc *crdt.Doc, text string) bool {
	fragment := doc.GetXmlFragment(proofFragment)
	for deadline := time.Now().Add(elSettleMax); ; time.Sleep(elSettlePoll) {
		held := false
		doc.View(func(view *crdt.ApplyView) {
			for _, child := range view.XMLChildren(fragment) {
				paragraph, ok := child.(*crdt.YXmlElement)
				if !ok || paragraph.NodeName != "paragraph" {
					continue
				}
				children := view.XMLChildren(paragraph)
				if len(children) != 1 {
					continue
				}
				if run, ok := children[0].(*crdt.YXmlText); ok && view.TextString(&run.YText) == text {
					held = true
					return
				}
			}
		})
		if held || time.Now().After(deadline) {
			return held
		}
	}
}

// elTypeMarker types marker, a space then ASCII letters and digits, over as many characters of a
// prose paragraph of doc in one transaction, as a browser types over a selection, and answers the
// update, or nil where no paragraph holds such characters. The text changes but its Markdown keeps
// its byte length, so a browser update of a document at the document limit is a real write within
// the limit, as the upload and the agent edit are. It takes the first window of lowercase letters
// and spaces, in an ASCII paragraph other than the revision token's, that starts at a space after
// a letter and ends before a letter: the writer writes such text as it is, so the window changes
// no Markdown syntax, and the marker's leading space stands beside no other.
func elTypeMarker(doc *crdt.Doc, marker string) []byte {
	fragment := doc.GetXmlFragment(proofFragment)
	var run *crdt.YXmlText
	var at, length int
	doc.View(func(view *crdt.ApplyView) {
		for _, child := range view.XMLChildren(fragment) {
			paragraph, ok := child.(*crdt.YXmlElement)
			if !ok || paragraph.NodeName != "paragraph" {
				continue
			}
			children := view.XMLChildren(paragraph)
			if len(children) != 1 {
				continue
			}
			candidate, ok := children[0].(*crdt.YXmlText)
			if !ok {
				continue
			}
			text := view.TextString(&candidate.YText)
			if strings.HasPrefix(text, "Revision token r") || strings.IndexFunc(text, func(r rune) bool { return r >= 0x80 }) >= 0 {
				continue
			}
			for i := 1; i+len(marker) < len(text)-1; i++ {
				if text[i] != ' ' || text[i-1] < 'a' || text[i-1] > 'z' || text[i+len(marker)] < 'a' || text[i+len(marker)] > 'z' {
					continue
				}
				if strings.IndexFunc(text[i:i+len(marker)], func(r rune) bool { return r != ' ' && (r < 'a' || r > 'z') }) >= 0 {
					continue
				}
				run, at, length = candidate, i, len(text)
				return
			}
		}
	})
	if run == nil {
		return nil
	}
	origin := &editOrigin{}
	var update []byte
	unsubscribe := doc.OnUpdate(func(encoded []byte, updateOrigin any) {
		if updateOrigin == origin {
			update = append([]byte(nil), encoded...)
		}
	})
	defer unsubscribe()
	doc.Transact(func(txn *crdt.Transaction) {
		if run.Len() == length {
			run.Delete(txn, at, len(marker))
			run.Insert(txn, at, marker, nil)
		}
	}, origin)
	return update
}
