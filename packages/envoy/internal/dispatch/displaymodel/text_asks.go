package displaymodel

import (
	wiredoc "github.com/sjawhar/envoy/dispatchwire/documents"
)

type TextAskWithTrees = wiredoc.TextAskWithTrees[DisplayTree]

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
