package displaymodel

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

type TextAskWithTrees struct {
	model.TextAsk
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
	AnswerTree    DisplayTree   `json:"answer_tree,omitempty"`
}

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
