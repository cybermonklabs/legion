package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosVersionBlocks answers read false: this commit's version route reads no
// ?blocks=true, so it lists no blocks and answers stored as it stores it.
func SkillScenariosVersionBlocks(stored string) (string, []model.ArtifactBlock, bool, error) {
	return stored, nil, false, nil
}
