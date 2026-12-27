package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func refuse(w http.ResponseWriter) {
	_ = apirefusal.ErrorBody{Code: "NOT_FOUND", Error: "not found"} // want "a refusal body built outside apirefusal's newBody"
}
