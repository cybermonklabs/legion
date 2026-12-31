package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosSeparateAsks = true

func skillScenariosSetCapturedAsk(node *pmdoc.Node, ask model.Ask, copied string) {
	keptAskState(asks.Ask(ask), copied)(node)
}

func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return servedAskTree(tree, false)
}
