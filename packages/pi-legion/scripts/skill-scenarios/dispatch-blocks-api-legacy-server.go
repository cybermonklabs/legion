package api

import "net/http"

func skillScenariosServer() *server {
	return &server{}
}

func skillScenariosRequest(r *http.Request, human bool) *http.Request {
	return r.WithContext(skillScenariosCarryCaller(r.Context(), resolvedCaller{human: human}))
}

func skillScenariosUploadArtifactFor(w http.ResponseWriter, r *http.Request) {
	skillScenariosServer().uploadArtifactFor(w, r, artifactTarget{})
}

func skillScenariosReadUpload(w http.ResponseWriter, r *http.Request, multipart bool) (*SkillScenariosUpload, string) {
	input, ok := skillScenariosUploadInput(w, r, multipart)
	if !ok {
		return nil, ""
	}
	return &SkillScenariosUpload{
		Name: input.name, Content: input.content, Summary: input.summary, Actor: input.supplied,
		Precondition: skillScenariosUploadPrecondition(input), Blank: input.blank,
	}, input.contentType
}
