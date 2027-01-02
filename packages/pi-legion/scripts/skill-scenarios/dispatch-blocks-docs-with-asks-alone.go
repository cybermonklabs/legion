package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosSeparateAsks = true

func skillScenariosSetCapturedAsk(node *pmdoc.Node, _ model.Ask, _ string) {
	askReadableWrite(node)
}

func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return withoutAskServerAttributes(tree)
}
