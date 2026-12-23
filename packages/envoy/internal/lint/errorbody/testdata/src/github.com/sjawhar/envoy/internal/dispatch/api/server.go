// Package api writes refusals, through its writer and around it.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type errorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// WriteJSON writes body.
func WriteJSON(w http.ResponseWriter, status int, body any) {}

// writeError is the plant: a body of its own, beside the writer it should write through.
func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	WriteJSON(w, 400, errorBody{Code: code.Name(), Error: message}) // want `^errorbody: an errorBody literal outside writeVersionedError: write the refusal through writeError or writeErrorAt, which answer the code by the version of the request's route$`
}

// writeVersionedError writes every refusal's body.
func writeVersionedError(w http.ResponseWriter, code apicode.Code, status int, message string) {
	WriteJSON(w, status, errorBody{Code: code.Name(), Error: message}) // allowed: the writer
}

// madeUp makes a code of its own, and a condition behind a pointer.
func madeUp() (apicode.Code, *apicode.Condition) {
	code := apicode.Code{}            // want `^errorbody: an apicode\.Code literal outside package apicode: name a code through its constant, since the writers answer the zero Code 500 INTERNAL$`
	return code, &apicode.Condition{} // want `^errorbody: an apicode\.Condition literal outside package apicode`
}

// callerCodes lists codes by their constants, in a literal whose elements name no type.
var callerCodes = []apicode.Code{apicode.NoRoute} // allowed: a slice of codes, whose elements are the constants

// fallback is a body outside any function.
var fallback = errorBody{Code: "INTERNAL"} // want `^errorbody: an errorBody literal outside writeVersionedError`

type routeAnswer struct{ Body any }
type routeShape struct{ Refusals []routeAnswer }

func declareRow(makeShape func() routeShape) bool { return true }

var _ = declareRow(func() routeShape {
	return routeShape{Refusals: []routeAnswer{
		{Body: errorBody{}},
		{Body: errorBody{Code: "INTERNAL"}}, // want `^errorbody: an errorBody literal outside writeVersionedError`
	}}
})

func runtimeAnswer() routeAnswer {
	return routeAnswer{Body: errorBody{}} // want `^errorbody: an errorBody literal outside writeVersionedError`
}

func writeEmptyBody(w http.ResponseWriter) {
	WriteJSON(w, 400, errorBody{}) // want `^errorbody: an errorBody literal outside writeVersionedError`
}
