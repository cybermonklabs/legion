package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosSeparateAsks = false

func skillScenariosSetCapturedAsk(node *pmdoc.Node, ask model.Ask, copied string) {
	setAskServerAttributes(node, ask, copied, false)
}

func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return tree, false
}
