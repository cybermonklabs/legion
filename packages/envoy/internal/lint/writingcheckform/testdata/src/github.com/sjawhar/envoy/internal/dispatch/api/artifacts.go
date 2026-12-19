// Package api stands in for the server's package api: the multipart upload that reads its form by
// name, the route rows whose upload bodies declare fields, and the marks of the writing check.
package api

import (
	"encoding/json"
	"net/http"
	"strings"
)

type server struct{}

type actor struct {
	Kind string `json:"kind"`
}

// uploadSourceField is the form value the browser's file picker names itself in.
const uploadSourceField = "source"

// multipartJSONField decodes one form value as JSON, read through its parameter: the name is read
// where its caller names it.
func multipartJSONField[T any](s *server, w http.ResponseWriter, r *http.Request, field string) (*T, bool) {
	var read T
	return &read, json.NewDecoder(strings.NewReader(r.FormValue(field))).Decode(&read) == nil
}

// multipartArtifactUpload reads the form by name in each way the rule reads: a method of the
// request, the JSON field reader instantiated, and a key of the form's values, a literal or a
// constant.
func (s *server) multipartArtifactUpload(w http.ResponseWriter, r *http.Request) {
	if _, read := multipartJSONField[actor](s, w, r, "actor"); !read {
		return
	}
	if _, exists := r.MultipartForm.Value["primary"]; exists {
		return
	}
	_ = r.FormValue("name")
	_, _, _ = r.FormFile("file")
	_ = r.MultipartForm.Value["content"]
	_ = r.MultipartForm.Value[uploadSourceField]
	_ = strings.TrimSpace(r.FormValue("summary"))
	_ = r.PostFormValue("precondition") // want `^\Qwritingcheckform: the multipart upload reads the form value "precondition", which artifactUploadFormValues does not mark\E`
	_ = r.FormValue("made_up")          // want `^\Qwritingcheckform: the multipart upload reads the form value "made_up", which artifactUploadFormValues does not mark\E`
	field := "computed"
	_ = r.FormValue(field) // allowed: a name read through a variable is read where it is named
}
