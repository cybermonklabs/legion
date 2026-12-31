package core

import (
	"net/http"
	"net/http/httptest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const SkillScenariosMaxArtifactBlobSize = maxArtifactBlobSize

type skillScenariosUploadInput struct {
	Name         string
	Content      []byte
	Summary      string
	Actor        *model.Actor
	Precondition *model.EditPrecondition
	Blank        bool
	ContentType  string
}

func SkillScenariosReadUploadInput(w http.ResponseWriter, r *http.Request) (skillScenariosUploadInput, bool) {
	s := &Server{}
	var prepared ArtifactUploadPreparation
	defer prepared.Close()
	s.PrepareArtifactUpload(w, r, &prepared, ArtifactUploadMediaType(r))
	if prepared.Err != nil {
		s.WriteHandlerError(w, httptest.NewRequest(http.MethodPost, "/api/v1", nil), prepared.Err)
		return skillScenariosUploadInput{}, false
	}
	input, ok := s.readPreparedArtifactUpload(w, r, &prepared)
	if !ok {
		return skillScenariosUploadInput{}, false
	}
	return skillScenariosUploadInput{
		Name: input.name, Content: input.content, Summary: input.summary, Actor: input.Supplied,
		Precondition: input.precondition, Blank: input.blank, ContentType: input.contentType,
	}, true
}

func SkillScenariosArtifactKind(mediaType, declared string, content []byte) (string, string) {
	return artifactKind(mediaType, declared, content)
}

func SkillScenariosArtifactKindMismatch(name string, artifact model.Artifact, kind string) error {
	return artifactKindMismatch(name, artifact, kind)
}

func SkillScenariosBlankWrite(name string, artifact model.Artifact) error {
	return blankWriteToADocumentThatExists(name, artifact)
}

func SkillScenariosCreateRoleName(name, slug, role string) error {
	return createRoleNameRefusal(name, slug, role)
}

func SkillScenariosDocumentText(content []byte, multipart bool) error {
	return documentTextRefusal(content, multipart)
}

func SkillScenariosRoleNameRefusal(target ArtifactTarget, kind, name string, found *model.Artifact, minted string) error {
	return fileUnderRoleNameRefusal(target, kind, name, found, minted)
}

func SkillScenariosReplaceFields(ops []model.EditOp, body []byte) error {
	return replaceFieldsRefusal(ops, body)
}
