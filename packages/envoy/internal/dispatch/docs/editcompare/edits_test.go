//go:build testhooks

package editcompare

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// edit is one line of testdata/answers.jsonl, and of the files that EDITS_WRITE and EDITS_AGAINST name.
// The last block of Document stands Times times where that is not 0.
type edit struct {
	Name     string                 `json:"name,omitempty"`
	Document json.RawMessage        `json:"document"`
	Times    int                    `json:"times,omitempty"`
	Ops      []model.EditOp         `json:"ops"`
	Guard    guard                  `json:"guard,omitzero"`
	Shapes   []string               `json:"shapes,omitempty"`
	Answer   docs.EditAnswerForTest `json:"answer,omitzero"`
}

// guard is a model.EditPrecondition whose every field has a name in JSON.
type guard struct {
	Document    string                        `json:"document,omitempty"`
	Blocks      []model.EditBlockPrecondition `json:"blocks,omitempty"`
	DeleteCount *int64                        `json:"deleteCount,omitempty"`
	Removal     model.RemovalRule             `json:"removal,omitempty"`
}

func (e edit) tree() (*pmdoc.Node, error) {
	tree, err := pmdoc.NodeFromJSONForTest(e.Document)
	if err != nil {
		return nil, err
	}
	if e.Times > 0 && len(tree.Children) == 0 {
		return nil, fmt.Errorf("the edit %q repeats a block of an empty document", e.Name)
	}
	for range e.Times - 1 {
		tree.Children = append(tree.Children, tree.Children[len(tree.Children)-1].Clone())
	}
	return tree, nil
}

func (e edit) answered() (docs.EditAnswerForTest, error) {
	tree, err := e.tree()
	if err != nil {
		return docs.EditAnswerForTest{}, err
	}
	return docs.AnswerEditForTest(tree, e.Ops, model.EditPrecondition(e.Guard))
}
