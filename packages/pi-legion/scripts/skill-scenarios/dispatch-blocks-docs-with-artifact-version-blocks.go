// This file is the skill-scenario rig's, not Dispatch's: one of the four forms of the
// version-blocks glue through which dispatch-blocks.go answers GET
// /api/v1/artifacts/{id}/versions/{number} with ?blocks=true for a version that stores markdown,
// the form for a commit whose docs package declares VersionBlocks(artifactID string, stored
// versions.Stored) (string, []model.ArtifactBlock, error), which that route calls for blocks=true
// with the version as the versions accessor read it (api/artifacts.go serveArtifactVersion) and
// whose blocks without a written id take the id the artifact and their content derive.
// dispatch-blocks-glue.ts versionBlocksGlue reads that declaration in the checkout the program is
// built in, and dispatch-blocks.ts buildDispatchBlocks adds this form to the docs package (`go
// build -overlay`); dispatch-blocks-docs-with-stored-version-blocks.go,
// dispatch-blocks-docs-with-version-blocks.go and dispatch-blocks-docs-without-version-blocks.go
// are the other forms. It holds the call of Dispatch's own function alone.

package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
