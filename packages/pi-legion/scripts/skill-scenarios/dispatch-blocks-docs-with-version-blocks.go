package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosVersionBlocks is what the version route reads of stored, a version's markdown,
// for ?blocks=true: VersionBlocks' rendering of it and its typed blocks, or VersionBlocks'
// refusal, with read true, since this commit's route reads the parameter.
func SkillScenariosVersionBlocks(stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, err = VersionBlocks(stored)
	return markdown, blocks, true, err
}
