package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

type CallbackError struct {
	Code        string
	Description string
	URI         string
}

func (e *CallbackError) Error() string {
	code := redact.Code(e.Code)
	switch {
	case code == "":
		return "sign-in callback: the sign-in server refused, and its error code is not printed"
	case e.Description == "":
		return "sign-in callback: " + code
	}
	return fmt.Sprintf("sign-in callback %s: %s", code, redact.Description(e.Description))
}

// IssuerRefusalFields is the sign-in issuer's own refusal that err wraps, of a callback
// (CallbackError) or of the code exchange (oauth2.RetrieveError), as the fields oauth_error and
// oauth_description of a sign-in log line. An error that wraps neither has no field, nor has a
// refusal whose code redact.Code does not print. The description is left out where the refusal
// names an error_uri.
func IssuerRefusalFields(err error) []any {
	var code, description, uri string
	var callback *CallbackError
	var exchange *oauth2.RetrieveError
	switch {
	case errors.As(err, &callback):
		code, description, uri = callback.Code, callback.Description, callback.URI
	case errors.As(err, &exchange):
		code, description, uri = exchange.ErrorCode, exchange.ErrorDescription, exchange.ErrorURI
	}
	printed := redact.Code(code)
	if printed == "" {
		return nil
	}
	fields := []any{"oauth_error", printed}
	if words := redact.Description(description); words != "" && uri == "" {
		fields = append(fields, "oauth_description", words)
	}
	return fields
}

func ParseCallback(req *http.Request) (code, state string, err error) {
	q := req.URL.Query()
	if errCode := q.Get("error"); errCode != "" {
		return "", "", &CallbackError{Code: errCode, Description: q.Get("error_description"), URI: q.Get("error_uri")}
	}
	code = strings.TrimSpace(q.Get("code"))
	state = strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		return "", "", errors.New("missing code or state in callback")
	}
	if len(code) > oidc.MaxCallbackCode {
		return "", "", fmt.Errorf("the callback's code is longer than %d bytes", oidc.MaxCallbackCode)
	}
	return code, state, nil
}
