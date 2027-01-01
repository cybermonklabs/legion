package pmdoc

import (
	"errors"
	"fmt"
	"testing"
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
