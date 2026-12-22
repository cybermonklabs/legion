// This file is the skill-scenario rig's, not Dispatch's: one of the four forms of the
// version-blocks glue through which dispatch-blocks.go answers GET
// /api/v1/artifacts/{id}/versions/{number} with ?blocks=true for a version that stores markdown,
// the form for a commit whose docs package declares no VersionBlocks: that commit's version route
// reads no `blocks` parameter and answers a version as it answers it without one.
// dispatch-blocks-glue.ts versionBlocksGlue reads the docs package of the checkout the program is
// built in, and dispatch-blocks.ts buildDispatchBlocks adds this form to it (`go build -overlay`);
// dispatch-blocks-docs-with-artifact-version-blocks.go,
// dispatch-blocks-docs-with-stored-version-blocks.go and
// dispatch-blocks-docs-with-version-blocks.go are the other forms.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosVersionBlocks answers read false: this commit's version route reads no
// ?blocks=true, so it lists no blocks and answers stored as it stores it, whatever the artifact.
func SkillScenariosVersionBlocks(_, stored string) (string, []model.ArtifactBlock, bool, error) {
	return stored, nil, false, nil
}
