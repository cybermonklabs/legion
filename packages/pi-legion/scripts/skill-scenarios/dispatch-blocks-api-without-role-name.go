package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosRoleNameRefusal refuses nothing: this commit's upload route stores a new file
// under a role document's slug as a file that carries no role, and compares the kind of one it finds
// (artifactKindMismatch).
func SkillScenariosRoleNameRefusal(_, _, _ string, _ *model.Artifact, _ string) error {
	return nil
}
