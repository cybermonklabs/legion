package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosCheckBlockRule = false

func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	return renderTree(tree)
}

func skillScenariosPreconditionRefusal(_ *batchTree, _ []model.EditOp, err error) error {
	return err
}
