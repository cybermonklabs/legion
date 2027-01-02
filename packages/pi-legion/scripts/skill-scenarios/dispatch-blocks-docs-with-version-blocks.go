package docs

import "github.com/cybermonklabs/legion/dispatch/internal/model"

func SkillScenariosVersionBlocks(_, stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, err = VersionBlocks(stored)
	return markdown, blocks, true, err
}
