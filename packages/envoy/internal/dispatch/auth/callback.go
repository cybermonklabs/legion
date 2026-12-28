package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

type CallbackError struct {
	Code        string
	Description string
}

func (e *CallbackError) Error() string {
	code := redact.Description(e.Code)
	if e.Description != "" {
		return fmt.Sprintf("sign-in callback %s: %s", code, redact.Description(e.Description))
	}
	return "sign-in callback: " + code
}

func ParseCallback(req *http.Request) (code, state string, err error) {
	q := req.URL.Query()
	if errCode := q.Get("error"); errCode != "" {
		return "", "", &CallbackError{Code: errCode, Description: q.Get("error_description")}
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
