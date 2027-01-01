package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// SkillScenariosVersionBlocks is what the version route reads of stored, a version's markdown of
// the artifact artifactID, for ?blocks=true: VersionBlocks' rendering of it and its typed blocks,
// or VersionBlocks' refusal, with read true, since this commit's route reads the parameter. The
// version declares no schema version, as the rig holds its markdown alone, so VersionBlocks admits
// it as it admits a version written before versions recorded one.
func SkillScenariosVersionBlocks(artifactID, stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, err = VersionBlocks(artifactID, versions.Stored{Text: stored})
	return markdown, blocks, true, err
}
