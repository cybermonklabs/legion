package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosCreateRoleName refuses nothing: this commit makes no refusal of a create with no
// content at a role's slug.
func SkillScenariosCreateRoleName(_, _, _ string) error {
	return nil
}

// SkillScenariosBlankWrite refuses nothing: this commit makes no refusal of a write with no
// content under a held name.
func SkillScenariosBlankWrite(_ string, _ model.Artifact) error {
	return nil
}
