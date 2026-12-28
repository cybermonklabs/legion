package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosCheckBlockRule = true

func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	canonical, _, _, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(canonical)
	if err != nil {
		return "", renderTreeError(err)
	}
	return canonical, nil
}

func skillScenariosPreconditionRefusal(start *batchTree, ops []model.EditOp, err error) error {
	return adviseRemovedPreconditionBlock(start, ops, err)
}
