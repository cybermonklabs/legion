package documents

import (
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var (
	SkillScenariosArtifactKind         = artifactKind
	SkillScenariosArtifactKindMismatch = artifactKindMismatch
	SkillScenariosBlankWrite           = blankWriteToADocumentThatExists
	SkillScenariosCreateRoleName       = createRoleNameRefusal
	SkillScenariosRoleNameRefusal      = fileUnderRoleNameRefusal
)

func SkillScenariosReadUploadInput(w http.ResponseWriter, r *http.Request) (documentkit.ArtifactUploadInput, bool) {
	s := &Server{Server: &core.Server{}}
	var prepared documentkit.ArtifactUploadPreparation
	defer prepared.Close()
	(&documentkit.Server{Server: s.Server}).PrepareArtifactUpload(w, r, &prepared, documentkit.ArtifactUploadMediaType(r))
	if prepared.Err != nil {
		s.WriteHandlerError(w, httptest.NewRequest(http.MethodPost, "/api/v1", nil), prepared.Err)
		return documentkit.ArtifactUploadInput{}, false
	}
	return s.readPreparedArtifactUpload(w, r, &prepared)
}
