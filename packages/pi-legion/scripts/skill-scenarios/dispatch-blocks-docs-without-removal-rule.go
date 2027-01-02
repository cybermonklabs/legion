package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

const SkillScenariosRemovalRule = false

func skillScenariosJudgedBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return skillScenariosBatch(start, ops)
}
