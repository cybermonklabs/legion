package docs

import "github.com/cybermonklabs/legion/dispatch/internal/model"

const SkillScenariosRemovalRule = true

func skillScenariosJudgedBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyJudgedBatch(start, ops, refuseUnquotedRemoval(start.node), func(*batchTree, model.EditOp) error { return nil }, notInTransaction)
}
