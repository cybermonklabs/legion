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

var noCode = apicode.Code{} // want "an apicode.Code literal outside package apicode"

var noCondition = apicode.Condition{} // want "an apicode.Condition literal outside package apicode"

type routeAnswer struct {
	Status int
	Body   any
}

func declareRow(answers []routeAnswer) bool { return true }

var _ = declareRow([]routeAnswer{{Status: http.StatusConflict, Body: errorBody{}}})

var outsideARow = []routeAnswer{{Status: http.StatusConflict, Body: errorBody{}}} // want "a refusal body built outside apirefusal's newBody"

type openAPIEmitter struct{}

func (e *openAPIEmitter) schema(value any) map[string]any { return nil }

var problemSchema = (&openAPIEmitter{}).schema(dispatchwire.Problem{})

func refuseWithAnEmptyBody(w http.ResponseWriter, status int) {
	WriteJSON(w, status, errorBody{}) // want "a refusal body built outside apirefusal's newBody"
}
