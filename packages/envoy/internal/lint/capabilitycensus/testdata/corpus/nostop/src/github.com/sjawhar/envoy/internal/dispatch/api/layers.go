package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The decoder's route layers, each of which judgeStep, which judges nothing here, must reach.

// corpus: nostop/nc10-readv2body
func (s *server) readV2Body(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Body-Project") == "foreign" {
			writeError(w, r, apicode.ProjectScope, "the body names another project")
			return
		}
		next(w, r)
	}
}

// corpus: nostop/nc11-readv2query
func (s *server) readV2Query(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Query-Project") == "foreign" {
			writeError(w, r, apicode.ProjectScope, "the query names another project")
			return
		}
		next(w, r)
	}
}

// corpus: nostop/nc12-readv2upload
func (s *server) readV2Upload(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upload-Project") == "foreign" {
			writeError(w, r, apicode.ProjectScope, "the upload names another project")
			return
		}
		next(w, r)
	}
}
