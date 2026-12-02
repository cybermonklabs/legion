// Package routes is the router beside package api.
package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// errorBody is a body type of the router's own, which the rule reads by its name.
type errorBody struct{ Code string }

// writeCodeError writes a refusal whose code is a string.
func writeCodeError(w http.ResponseWriter, code string) {
	api.WriteJSON(w, 421, map[string]string{"code": code}) // allowed: a code written as a string
}

// refuse makes a condition and a body of its own.
func refuse(w http.ResponseWriter) {
	_ = apicode.Condition{}                     // want `^errorbody: an apicode\.Condition literal outside package apicode`
	api.WriteJSON(w, 400, errorBody{Code: "X"}) // want `^errorbody: an errorBody literal outside writeVersionedError`
}
