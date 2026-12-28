package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosCheckBlockRule = true

func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	canonical, _, _, err := renderTreeWithLayout(tree)
	return canonical, err
}

func skillScenariosPreconditionRefusal(start *batchTree, ops []model.EditOp, err error) error {
	return adviseRemovedPreconditionBlock(start, ops, err)
}
