package api

import "net/http"

type errorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func WriteJSON(w http.ResponseWriter, status int, body any) {}

func writeVersionedError(w http.ResponseWriter, code string) {
	WriteJSON(w, http.StatusBadRequest, errorBody{Code: code})
}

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
	WriteJSON(w, http.StatusBadRequest, errorBody{}) // want `^errorbody: an errorBody literal outside writeVersionedError`
}
