package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func SkillScenariosRoleNameRefusal(key, kind, name string, found *model.Artifact, minted string) error {
	return fileUnderRoleNameRefusal(artifactTarget{IssueKey: &key}, kind, name, found, minted)
}
