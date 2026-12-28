package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func SkillScenariosCreateRoleName(name, slug, role string) error {
	return createRoleNameRefusal(name, slug, role)
}

func SkillScenariosBlankWrite(name string, artifact model.Artifact) error {
	return blankWriteToADocumentThatExists(name, artifact)
}
