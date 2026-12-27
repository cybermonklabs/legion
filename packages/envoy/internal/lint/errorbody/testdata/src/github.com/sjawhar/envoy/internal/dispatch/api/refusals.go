package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type errorBody = apirefusal.ErrorBody

func WriteJSON(w http.ResponseWriter, status int, body any) {}

func refuseBehindTheWriter(w http.ResponseWriter) {
	WriteJSON(w, http.StatusBadRequest, errorBody{Code: "INVALID_QUERY", Error: "bad query"}) // want "a refusal body built outside apirefusal's newBody"
	WriteJSON(w, http.StatusBadRequest, dispatchwire.Problem{Code: "INVALID_QUERY"})          // want "a refusal body built outside apirefusal's newBody"
}

var noCode = apicode.Code{} // want "an apicode.Code literal outside package apicode"

var noCondition = apicode.Condition{} // want "an apicode.Condition literal outside package apicode"

var schemas = []any{errorBody{}, dispatchwire.Problem{}}
