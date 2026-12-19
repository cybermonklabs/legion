// Package api stands in for a package api the rule sees too little of: the JSON field reader is
// gone, the upload reads no file, no row takes an upload body, the summary is not marked prose,
// the content is not marked at all, and the registry marks no JSON upload.
package api // want `^\Qwritingcheckform: package api declares no multipartJSONField, which reads a multipart upload's form by name\E` `^\Qwritingcheckform: no /api/v2 row of api's route table takes an upload body\E`

import "net/http"

type server struct{}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route struct{}) bool { return true }

func declareRow(row func(*server) routeRow) bool { return true }

func (s *server) multipartArtifactUpload(w http.ResponseWriter, r *http.Request) { // want `^\Qwritingcheckform: the rule reads no file form value off the multipart upload (writingcheckform.Readers), so it would pass by seeing nothing\E`
	_ = r.FormValue("summary")
}
