// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the role-name
// glue through which dispatch-blocks.go refuses an upload of a file or an image under the name of
// an issue's document that plays a role as Dispatch's upload route refuses it, the form for a
// commit whose api package declares no fileUnderRoleNameRefusal, whose upload route makes no such
// refusal. dispatch-blocks-glue.ts declarationsOf reads the api package of the checkout the
// program is built in, roleNameGlue chooses this form by what it declares, and dispatch-blocks.ts
// buildDispatchBlocks adds this form to it (`go build -overlay`);
// dispatch-blocks-api-with-role-name.go is the other form.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosRoleNameRefusal refuses nothing: this commit's upload route stores a new file
// under a role document's slug as a file that carries no role, and compares the kind of one it finds
// (artifactKindMismatch).
func SkillScenariosRoleNameRefusal(_, _, _ string, _ *model.Artifact, _ string) error {
	return nil
}
