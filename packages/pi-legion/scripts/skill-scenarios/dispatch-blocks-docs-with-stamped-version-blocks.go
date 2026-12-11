// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the
// version-blocks glue through which dispatch-blocks.go answers GET
// /api/v1/artifacts/{id}/versions/{number} with ?blocks=true for a version that stores markdown,
// the form for a commit whose docs package declares VersionBlocks(stored string, stamp *int)
// (string, []model.ArtifactBlock, bool, error), which reads a version by its renderer stamp and
// answers its rendering's grammar too; that route calls it for blocks=true (api/artifacts.go
// serveArtifactVersion). dispatch-blocks-glue.ts versionBlocksGlue reads that declaration in the
// checkout the program is built in, and dispatch-blocks.ts buildDispatchBlocks adds this form to
// the docs package (`go build -overlay`); dispatch-blocks-docs-with-version-blocks.go and
// dispatch-blocks-docs-without-version-blocks.go are the other forms. It holds the call of
// Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosVersionBlocks is what the version route reads of stored, a version's markdown,
// for ?blocks=true: VersionBlocks' rendering of it and its typed blocks, or VersionBlocks'
// refusal, with read true, since this commit's route reads the parameter. The rig's request
// carries the version's markdown alone, so stored is read as a version with no renderer stamp is.
func SkillScenariosVersionBlocks(stored string) (markdown string, blocks []model.ArtifactBlock, read bool, err error) {
	markdown, blocks, _, err = VersionBlocks(stored, nil)
	return markdown, blocks, true, err
}
