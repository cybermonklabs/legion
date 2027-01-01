package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func SkillScenariosVersionBlocks(_, stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, err = VersionBlocks(stored)
	return markdown, blocks, true, err
}
