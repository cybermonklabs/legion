package api

import "net/http"

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyUpload
)

type requestBody struct {
	Kind bodyKind
	Type any
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
	Body    requestBody
}

func declareRoute(route struct{}) bool { return true }

func declareRow(row func(*server) routeRow) bool { return true }

// uploadMeta is embedded with no JSON name, so its members are the upload's own.
type uploadMeta struct {
	Primary bool `json:"primary"`
}

// uploadFields are the fields the /api/v2 upload declares beside its file: marked ones, a field
// promoted from an embedded struct, a field json leaves out, an unexported one, and the plant, a
// label nothing marks.
type uploadFields struct {
	uploadMeta
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	Ignored string `json:"-"`
	secret  string
	Label   string `json:"label"`
}

func (s *server) upload(w http.ResponseWriter, r *http.Request) {}

var _ = declareRow(func(s *server) routeRow { // want `^\Qwritingcheckform: POST /api/v2/uploads declares the upload field "label", which artifactUploadFormValues does not mark\E`
	return routeRow{Method: http.MethodPost, Pattern: "/uploads", Handler: s.upload, Body: requestBody{Kind: bodyUpload, Type: uploadFields{}}}
})

// A JSON body is no upload's form, whatever its fields.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/notes", Handler: s.upload, Body: requestBody{Kind: bodyJSON, Type: actor{}}}
})
