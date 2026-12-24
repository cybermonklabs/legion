package auth

import (
	"errors"
	"net/http"
)

type CallbackError struct{ Description string }

func (e *CallbackError) Error() string { return e.Description }

// ParseCallback answers the issuer's error as a CallbackError, and a malformed callback as an error
// of its own.
func ParseCallback(req *http.Request) (code, state string, err error) {
	if description := req.URL.Query().Get("error"); description != "" {
		return "", "", &CallbackError{Description: description}
	}
	return "", "", errors.New("missing code or state in callback")
}
