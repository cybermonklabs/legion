package docs

import "github.com/cybermonklabs/legion/dispatch/internal/model"

const SkillScenariosRemovalRule = false

func skillScenariosJudgedBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return skillScenariosBatch(start, ops)
}
