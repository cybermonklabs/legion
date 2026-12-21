package api

import "net/http"

// sample serves a route that names no key, and reads one in each form this package reads a key
// in.
func (s *server) sample(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	_ = query.Get("by_get")                   // want `^querykeys: sample\.go reads the query key "by_get"`
	_ = query.Has("by_has")                   // want `^querykeys: sample\.go reads the query key "by_has"`
	_ = query["by_named_index"]               // want `^querykeys: sample\.go reads the query key "by_named_index"`
	_, _ = r.URL.Query()["by_call_index"]     // want `^querykeys: sample\.go reads the query key "by_call_index"`
	_ = r.URL.Query().Get("by_call_get")      // want `^querykeys: sample\.go reads the query key "by_call_get"`
	_ = r.FormValue("by_form_value")          // want `^querykeys: sample\.go reads "by_form_value" with FormValue, which reads the URL's query as well as the body, and neither a parameters struct nor the multipart body of a route this file serves names it: add it to that route's query struct or to its request body$`
	_ = r.PostFormValue("by_post_form_value") // want `^querykeys: sample\.go reads "by_post_form_value" with PostFormValue, which reads the body alone, and neither a parameters struct nor the multipart body of a route this file serves names it: add it to that route's request body$`
}
