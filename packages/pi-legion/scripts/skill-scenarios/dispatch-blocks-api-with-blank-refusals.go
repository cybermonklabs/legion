package api

import "github.com/cybermonklabs/legion/dispatch/internal/model"

func SkillScenariosCreateRoleName(name, slug, role string) error {
	return createRoleNameRefusal(name, slug, role)
}

func SkillScenariosBlankWrite(name string, artifact model.Artifact) error {
	return blankWriteToADocumentThatExists(name, artifact)
}
