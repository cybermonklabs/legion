package routes

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

func authCallback(w http.ResponseWriter, req *http.Request, err error) {
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
	var cbErr *auth.CallbackError
	if errors.As(err, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
		return
	}
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // allowed: the issuer's error was ruled out
}

func authDevSignIn(w http.ResponseWriter, req *http.Request, err error) {
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
}
