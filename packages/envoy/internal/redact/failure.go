package redact

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/oauth2"
)

func Class(err error) error {
	if err == nil {
		return nil
	}
	text := class(err, "the server")
	var worded *classified
	var re *oauth2.RetrieveError
	if !errors.As(err, &worded) && errors.As(err, &re) && re.Response != nil && RegisteredCode(re.ErrorCode) && !Cut(re.Body) {
		text += " " + re.ErrorCode
		err = &printed{error: err, code: re.ErrorCode}
	}
	return &classified{text, err}
}

func Masked(err error, text string) error {
	if err == nil {
		return nil
	}
	return &classified{text, err}
}

func BrokerAnswer(err error) (*oauth2.RetrieveError, bool) {
	switch e := err.(type) {
	case nil, *classified, *called:
		return nil, false
	case *oauth2.RetrieveError:
		return e, true
	case interface{ Unwrap() error }:
		return BrokerAnswer(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, branch := range e.Unwrap() {
			if re, ok := BrokerAnswer(branch); ok {
				return re, true
			}
		}
	}
	return nil, false
}

// Refusal returns the code and the description that Class, Cause or CauseAt printed of the token
// endpoint's refusal err wraps, the description as Description prints it. Both are "" where they
// withheld the answer, and the description where they printed its code alone.
func Refusal(err error) (code, description string) {
	switch e := err.(type) {
	case *classified:
		if answer, ok := e.err.(*printed); ok {
			return answer.code, answer.description
		}
		return "", ""
	case *oauth2.RetrieveError:
		if _, coded := codedAnswer(e); coded {
			return e.ErrorCode, Description(e.ErrorDescription)
		}
	case interface{ Unwrap() error }:
		return Refusal(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, branch := range e.Unwrap() {
			if code, description := Refusal(branch); code != "" {
				return code, description
			}
		}
	}
	return "", ""
}

func Answered(status int, body []byte) string {
	text := fmt.Sprintf("the server answered HTTP %d", status)
	var answer struct {
		Error json.RawMessage `json:"error"`
	}
	if Cut(body) || json.Unmarshal(body, &answer) != nil || len(answer.Error) == 0 {
		return text
	}
	var code string
	if json.Unmarshal(answer.Error, &code) != nil {
		var google struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(answer.Error, &google) != nil {
			return text
		}
		code = google.Status
	}
	if RegisteredCode(code) {
		text += " " + code
	}
	return text
}

// RegisteredCode reports whether code is one of the error codes a refusal may print
// (answerCodes). Such a code is a constant of the specification that registers it, the same
// whichever server answers it, so a caller that prints it prints no text the server chose; any
// other code is the server's own text.
func RegisteredCode(code string) bool { return answerCodes[code] }

var answerCodes = map[string]bool{
	"invalid_request": true, "invalid_client": true, "invalid_grant": true, "unauthorized_client": true,
	"unsupported_grant_type": true, "invalid_scope": true, "invalid_token": true, "insufficient_scope": true,
	"authorization_pending": true, "slow_down": true, "access_denied": true, "expired_token": true,
	"invalid_target": true, "invalid_dpop_proof": true, "use_dpop_nonce": true, "server_error": true,
	"temporarily_unavailable": true, "interaction_required": true, "login_required": true, "consent_required": true,
	"INVALID_ARGUMENT": true, "FAILED_PRECONDITION": true, "OUT_OF_RANGE": true, "UNAUTHENTICATED": true,
	"PERMISSION_DENIED": true, "NOT_FOUND": true, "ABORTED": true, "ALREADY_EXISTS": true,
	"RESOURCE_EXHAUSTED": true, "CANCELLED": true, "DATA_LOSS": true, "UNKNOWN": true, "INTERNAL": true,
	"UNIMPLEMENTED": true, "UNAVAILABLE": true, "DEADLINE_EXCEEDED": true,
}

func File(err error) error {
	if err == nil {
		return nil
	}
	var path *fs.PathError
	var link *os.LinkError
	var call *os.SyscallError
	switch {
	case errors.As(err, &path):
		return &classified{operation(path.Op, path.Err), err}
	case errors.As(err, &link):
		return &classified{operation(link.Op, link.Err), err}
	case errors.As(err, &call):
		return &classified{operation(call.Syscall, call.Err), err}
	default:
		return &classified{"the call failed", err}
	}
}

func operation(op string, cause error) string {
	var errno syscall.Errno
	if errors.As(cause, &errno) {
		return op + ": " + errno.Error()
	}
	return op + " failed"
}
