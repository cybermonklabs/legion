package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosCreateRoleName is the upload route's own refusal of a create with no content
// under name, whose minted slug is the slug of the issue's role document.
func SkillScenariosCreateRoleName(name, slug, role string) error {
	return createRoleNameRefusal(name, slug, role)
}

// SkillScenariosBlankWrite is the upload route's own refusal of a write with no content under
// name, which names artifact, a document that exists.
func SkillScenariosBlankWrite(name string, artifact model.Artifact) error {
	return blankWriteToADocumentThatExists(name, artifact)
}
