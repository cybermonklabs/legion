package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func bypassWriter(w http.ResponseWriter, status int, body []byte) {
	_ = apirefusal.ErrorBody{Code: "X"}                                                 // want `^errorbody: an ErrorBody literal outside apirefusal`
	api.WriteJSON(w, http.StatusOK, map[string]string{"code": "X", "error": "refused"}) // want `^errorbody: a map with code and error keys`
	api.WriteJSON(w, http.StatusOK, map[string]string{"code": "X"})                     // allowed: no error key
	apirefusal.Relay(w, status, body)                                                   // want `^errorbody: apirefusal.Relay is only for`
	_ = apicode.Relayed("X", status)                                                    // want `^errorbody: apicode.Relayed is only for`
}
