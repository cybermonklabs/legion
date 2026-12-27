package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

// TextAskWithTrees is one entry of the asks member the text routes answer (model.TextAsk), with
// the trees of its texts: AnswerTree is the ProseMirror tree Answer is shown as, and
// SelectedTrees the trees of the labels the answer chose, one at each label's own index, both
// present only for a caller that sent `Dispatch-Trees: 1`. The entry itself is the docs
// package's, which reads it from the document and its asks; the trees are this read's own, so
// they stand on this shape, which embeds the entry and is published under its name, TextAsk.
type TextAskWithTrees struct {
	model.TextAsk
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
	AnswerTree    DisplayTree   `json:"answer_tree,omitempty"`
}

// TextAsksWithTrees is each entry of asks with no tree yet, in its order: the shape a text read
// answers its asks in, which shapes the trees once it has the request's reader.
func TextAsksWithTrees(asks []model.TextAsk) []TextAskWithTrees {
	if asks == nil {
		return nil
	}
	shaped := make([]TextAskWithTrees, len(asks))
	for index, ask := range asks {
		shaped[index] = TextAskWithTrees{TextAsk: ask}
	}
	return shaped
}
