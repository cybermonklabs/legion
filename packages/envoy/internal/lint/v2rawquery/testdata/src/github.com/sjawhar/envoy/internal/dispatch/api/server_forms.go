package api

import "net/http"

// clearFormV2 is a /api/v2 handler that clears the parsed form, which reads nothing of it, and
// sets one key of it or the form to another value, each of which reads it.
func (s *server) clearFormV2(w http.ResponseWriter, r *http.Request) {
	r.Form = nil                  // allowed: clearing the form reads nothing of it
	r.Form, r.PostForm = nil, nil // allowed: likewise, beside another field
	r.Form["key"] = nil
	r.Form = r.PostForm
	r.URL.RawQuery = ""
}
