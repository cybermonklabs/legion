package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type errorBody = apirefusal.ErrorBody

func WriteJSON(w http.ResponseWriter, status int, body any) {}

func refuseBehindTheWriter(w http.ResponseWriter, status int) {
	WriteJSON(w, status, errorBody{Code: "INVALID_QUERY", Error: "bad query"}) // want "a refusal body built outside apirefusal's newBody"
	WriteJSON(w, status, dispatchwire.Problem{Code: "INVALID_QUERY"})          // want "a refusal body built outside apirefusal's newBody"
}

func refuseWithAMap(w http.ResponseWriter, status int) {
	WriteJSON(w, status, map[string]any{"code": "FORBIDDEN", "error": "not yours"})             // want "a refusal map passed to a JSON write"
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "not yours", "code": "FORBIDDEN"}) // want "a refusal map passed to a JSON write"
	WriteJSON(w, http.StatusOK, map[string]any{"code": "a sign-in code", "state": "signed"})
	_ = map[string]string{"code": "FORBIDDEN", "error": "not written"}
}

func refuseWithAStatus(w http.ResponseWriter, status int, body any) {
	WriteJSON(w, http.StatusForbidden, body) // want "a write of the error status 403 outside apirefusal"
	w.WriteHeader(http.StatusNotFound)       // want "a write of the error status 404 outside apirefusal"
	WriteJSON(w, status, body)
	w.WriteHeader(status)
	WriteJSON(w, http.StatusCreated, body)
	w.WriteHeader(http.StatusNoContent)
}

type statusWriter struct{}

func (s *statusWriter) WriteHeader(status int) {}

func (s *statusWriter) WriteJSON(w http.ResponseWriter, status int, body any) {}

type answerStatus int

func (a answerStatus) WriteHeader(status int) {}

func refuseThroughAMethodExpression(w http.ResponseWriter, writer *statusWriter, body any) {
	http.ResponseWriter.WriteHeader(w, http.StatusForbidden)        // want "a write of the error status 403 outside apirefusal"
	(*statusWriter).WriteHeader(writer, 409)                        // want "a write of the error status 409 outside apirefusal"
	(*statusWriter).WriteJSON(writer, w, http.StatusConflict, body) // want "a write of the error status 409 outside apirefusal"
	http.ResponseWriter.WriteHeader(w, http.StatusNoContent)
	(*statusWriter).WriteJSON(writer, w, http.StatusOK, body)
	answerStatus.WriteHeader(http.StatusForbidden, http.StatusOK)
}

var noCode = apicode.Code{} // want "an apicode.Code literal outside package apicode"

var noCondition = apicode.Condition{} // want "an apicode.Condition literal outside package apicode"

type routeAnswer struct {
	Status int
	Body   any
}

func declareRow(answers any) bool { return true }

var _ = declareRow([]routeAnswer{{Status: http.StatusConflict, Body: errorBody{}}})

var _ = declareRow([]*routeAnswer{{Status: http.StatusConflict, Body: errorBody{}}})

var outsideARow = []routeAnswer{{Status: http.StatusConflict, Body: errorBody{}}} // want "a refusal body built outside apirefusal's newBody"

func refuseWithAnEmptyBody(w http.ResponseWriter, status int) {
	WriteJSON(w, status, errorBody{}) // want "a refusal body built outside apirefusal's newBody"
}
