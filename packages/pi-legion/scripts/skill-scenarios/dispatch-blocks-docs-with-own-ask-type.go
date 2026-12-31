package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosSeparateAsks = true

func skillScenariosSetCapturedAsk(node *pmdoc.Node, ask model.Ask, copied string) {
	keptAskState(asks.Ask(ask), copied)(node)
}

func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return servedAskTree(tree, false)
}
