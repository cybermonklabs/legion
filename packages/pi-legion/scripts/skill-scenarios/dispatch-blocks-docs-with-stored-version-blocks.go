package docs

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
)

func SkillScenariosVersionBlocks(_, stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, err = VersionBlocks(versions.Stored{Text: stored})
	return markdown, blocks, true, err
}
