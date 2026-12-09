// This file is the skill-scenario rig's, not Dispatch's. A checkout that declares servedAskTree
// instead of setAskServerAttributes holds answers on ask nodes. Its keptAskState writes only
// what versions keep; its text reader removes the remaining server attributes.
package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// This checkout's text reader returns ask state beside its attribute-free markdown.
const SkillScenariosSeparateAsks = true

func skillScenariosSetCapturedAsk(node *pmdoc.Node, ask model.Ask, copied string) {
	keptAskState(ask, copied)(node)
}

func skillScenariosServedAskTree(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return servedAskTree(tree, false)
}
