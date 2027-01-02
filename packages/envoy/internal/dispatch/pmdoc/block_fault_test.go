package pmdoc

import (
	"errors"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// A fault of the schema is held with the id of the innermost block that it is in, as the document
// stores that id, and with the same words. A block with no usable id gives none, and not the id of a
// block around it.
func TestAFaultOfTheSchemaHoldsTheIDOfItsInnermostBlock(t *testing.T) {
	t.Parallel()
	task := func(id Attr[string]) *Node {
		return &Node{
			Type: "plan_task", Attrs: Attrs{BlockID: id, Block: BlockValues{"needs": "bad"}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "A task."}}}},
		}
	}
	quoted := func(block *Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Attrs: Attrs{BlockID: Some("quote")}, Children: []*Node{block}}}}
	}
	for _, row := range []struct {
		name string
		id   Attr[string]
		want string
	}{
		{"an id", Some("task"), "task"},
		{"no id", Attr[string]{}, ""},
		{"an id with a NUL", Some("task\x00"), ""},
	} {
		words := validateNode(task(row.id), 1)
		err := quoted(task(row.id)).Validate()
		fault, held := errors.AsType[*BlockFault](err)
		if !held || fault.Block != row.want || fmt.Sprint(err) != fmt.Sprint(words) || !errors.Is(err, ErrSchema) {
			t.Errorf("a task with %s: %+v (held %t), want block %q and the words %v", row.name, fault, held, row.want, words)
		}
	}
}

// A text that the schema cannot hold stops the read of a live document before its check, and that fault
// holds the id of the block whose text it is too.
func TestAFaultThatTheReadOfALiveBlockMeetsHoldsItsID(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(*crdt.Transaction, *crdt.YXmlText){
		"an embed": func(txn *crdt.Transaction, text *crdt.YXmlText) {
			text.InsertEmbed(txn, 0, map[string]any{"bad": true}, nil)
		},
		"a mark that holds no object": func(txn *crdt.Transaction, text *crdt.YXmlText) {
			text.Insert(txn, 0, "Words", crdt.Attributes{"proofComment": true})
		},
	} {
		doc := crdt.New()
		fragment := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			quote, words, text := crdt.NewYXmlElement("blockquote"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
			fragment.InsertElement(txn, 0, quote)
			quote.SetAttribute(txn, BlockIDAttr, "quote")
			quote.InsertElement(txn, 0, words)
			words.SetAttribute(txn, BlockIDAttr, "words")
			words.InsertText(txn, 0, text)
			write(txn, text)
		})
		_, err := Read(fragment)
		if fault, held := errors.AsType[*BlockFault](err); !held || fault.Block != "words" || !errors.Is(err, ErrSchema) {
			t.Errorf("the read of a paragraph with %s: %v (held %t, %+v), want a fault of the schema in block words", name, err, held, fault)
		}
	}
}
