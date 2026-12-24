package api

import "net/http"

// uploadV1 and uploadV2 serve the multipart uploads, whose body names actor and precondition.
func (s *server) uploadV1(w http.ResponseWriter, r *http.Request) {
	_ = r.FormValue("actor")            // allowed: a field of the multipart body of the route it serves
	_ = r.PostFormValue("precondition") // allowed: a field of the body, its json options left out
	_ = r.URL.Query().Get("actor")      // want `^querykeys: artifacts\.go reads the query key "actor", which no parameters struct`
	_ = r.FormValue("stray")            // want `^querykeys: artifacts\.go reads "stray" with FormValue`
}

func (s *server) uploadV2(w http.ResponseWriter, r *http.Request) {
	_ = multipartJSONField(r, "actor")
}

// multipartJSONField reads one named JSON field of an upload's form.
func multipartJSONField(r *http.Request, field string) string {
	return r.FormValue(field) // allowed: querykeys.ReadsThroughAHelper pins it
}
