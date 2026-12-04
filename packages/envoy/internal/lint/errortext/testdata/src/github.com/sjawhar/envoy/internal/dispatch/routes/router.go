package routes

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const codeAuthParamsInvalid = "AUTH_PARAMS_INVALID"

func writeCodeError(http.ResponseWriter, int, string, string)            {}
func writeAPIRefusal(http.ResponseWriter, *http.Request, string, string) {}

func authCallback(w http.ResponseWriter, r *http.Request, err error) {
	var upstream *auth.CallbackError
	if errors.As(err, &upstream) {
		writeCodeError(w, 400, err.Error(), codeAuthParamsInvalid) // want `error text in a refusal message`
		return
	}
	writeCodeError(w, 400, err.Error(), codeAuthParamsInvalid) // allowed: the issuer's error was ruled out
	writeAPIRefusal(w, r, "CODE", err.Error())                 // want `error text in a refusal message`
}
