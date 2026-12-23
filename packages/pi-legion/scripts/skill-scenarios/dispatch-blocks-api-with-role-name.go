package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosRoleNameRefusal is fileUnderRoleNameRefusal's answer for an upload of kind under
// name on issue key, given found, the artifact the name or the slug finds, or nil, and minted, the
// slug a new artifact takes: the refusal, or nil where the route refuses nothing. Its target names
// the issue alone: of artifactTarget, fileUnderRoleNameRefusal and documentRole read IssueKey and
// no other member.
func SkillScenariosRoleNameRefusal(key, kind, name string, found *model.Artifact, minted string) error {
	return fileUnderRoleNameRefusal(artifactTarget{IssueKey: &key}, kind, name, found, minted)
}
