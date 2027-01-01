package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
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
// (CallbackError) or of the code exchange, as the fields oauth_error and oauth_description of a
// sign-in log line. An error that wraps neither has no field, nor has a refusal whose code
// redact.Code does not print. The fields of the code exchange hold what redact.Refusal says its
// text prints, so a refusal that the text withholds has none. The description is left out where
// the refusal names an error_uri.
func IssuerRefusalFields(err error) []any {
	var code, description string
	if callback, ok := errors.AsType[*CallbackError](err); !ok {
		code, description = redact.Refusal(err)
	} else {
		code = redact.Code(callback.Code)
		if callback.URI == "" {
			description = redact.Description(callback.Description)
		}
	}
	if code == "" {
		return nil
	}
	fields := []any{"oauth_error", code}
	if description != "" {
		fields = append(fields, "oauth_description", description)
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
