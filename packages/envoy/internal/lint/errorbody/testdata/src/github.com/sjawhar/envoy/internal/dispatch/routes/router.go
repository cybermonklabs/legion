package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func refuse(w http.ResponseWriter) {
	_ = apirefusal.ErrorBody{Code: "NOT_FOUND", Error: "not found"} // want "a refusal body built outside apirefusal's newBody"
}

func writeSignInRefusedPage(w http.ResponseWriter) {
	w.WriteHeader(http.StatusForbidden)
}

func writeAnotherPage(w http.ResponseWriter) {
	w.WriteHeader(http.StatusForbidden) // want "a write of the error status 403 outside apirefusal"
}
