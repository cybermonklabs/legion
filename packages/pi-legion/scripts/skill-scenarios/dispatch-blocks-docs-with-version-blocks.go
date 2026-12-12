// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the
// version-blocks glue through which dispatch-blocks.go answers GET
// /api/v1/artifacts/{id}/versions/{number} with ?blocks=true for a version that stores markdown,
// the form for a commit whose docs package declares VersionBlocks(stored string) (string,
// []model.ArtifactBlock, error), which that route calls for blocks=true (api/artifacts.go
// serveArtifactVersion). dispatch-blocks-glue.ts versionBlocksGlue reads that declaration in the
// checkout the program is built in, and dispatch-blocks.ts buildDispatchBlocks adds this form to
// the docs package (`go build -overlay`); dispatch-blocks-docs-with-stamped-version-blocks.go and
// dispatch-blocks-docs-without-version-blocks.go are the other forms. Its rendering is in the
// base grammar, stamped by the renderer-stamp glue as this build stamps its own output.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosVersionBlocks is what the version route reads of stored, a version's markdown,
// for ?blocks=true: VersionBlocks' rendering, its typed blocks and this build's renderer stamp,
// or VersionBlocks' refusal, with read true, since this commit's route reads the parameter.
func SkillScenariosVersionBlocks(stored string, _ *int) (markdown string, blocks []model.ArtifactBlock, renderer *int, read bool, err error) {
	markdown, blocks, err = VersionBlocks(stored)
	return markdown, blocks, SkillScenariosRenderingVersion(false), true, err
}
