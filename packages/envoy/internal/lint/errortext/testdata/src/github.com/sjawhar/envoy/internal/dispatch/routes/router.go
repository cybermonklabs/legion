package routes

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

type notIssuer struct{}

func (*notIssuer) Error() string { return "not the issuer's" }

// parseCallback passes on auth.ParseCallback's error, but it is another function, which may answer
// errors of its own.
func parseCallback(req *http.Request) (code, state string, err error) {
	return auth.ParseCallback(req)
}

// The allow list lets authCallback write the text of an error auth.ParseCallback returned where
// errors.As has found no *auth.CallbackError in it, on every path to the write.
func authCallback(w http.ResponseWriter, req *http.Request, other error) {
	_, _, err := auth.ParseCallback(req)
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
	var cbErr *auth.CallbackError
	if errors.As(err, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
		return
	}
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error())              // allowed: ParseCallback's own error, the issuer's ruled out
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, "callback: "+err.Error()) // allowed: the same after a fixed prefix

	_, _, again := auth.ParseCallback(req)
	if errors.As(again, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, "refused by the issuer")
	} else {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, again.Error()) // allowed: the guard's else
	}
	if !errors.As(again, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, again.Error()) // allowed: the negated guard's body
	}
	if errors.As(again, &cbErr) {
		slog.Info("the issuer refused the sign-in")
	}
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, again.Error()) // want `error text in a refusal message`

	var wrong *notIssuer
	if errors.As(again, &wrong) {
		return
	}
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, again.Error()) // want `error text in a refusal message`

	if !errors.As(other, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, other.Error()) // want `error text in a refusal message`
	}
	_, _, wrapped := parseCallback(req)
	if !errors.As(wrapped, &cbErr) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, wrapped.Error()) // want `error text in a refusal message`
	}
}

func authDevSignIn(w http.ResponseWriter, req *http.Request, err error) {
	apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error()) // want `error text in a refusal message`
}
