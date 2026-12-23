package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosCheckBlockRule = false

func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	return renderTree(tree)
}

func skillScenariosPreconditionRefusal(_ *batchTree, _ []model.EditOp, err error) error {
	return err
}
