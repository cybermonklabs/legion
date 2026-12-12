// This file is the skill-scenario rig's, not Dispatch's. The checkout's declaration of
// setAskServerAttributes selects it. The writer alone chooses the stored attributes and their
// values; this checkout's text routes render the same tree as its blocks route.
package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// This checkout's text response has no separate asks member.
const SkillScenariosSeparateAsks = false

func skillScenariosSetCapturedAsk(node *pmdoc.Node, ask model.Ask, copied string) {
	setAskServerAttributes(node, ask, copied, false)
}

// This checkout serves the stored tree unchanged, so it needs no second rendering.
func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return tree, false
}
