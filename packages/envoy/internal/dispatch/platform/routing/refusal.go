package routing

import (
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// CodeError is a refusal that a module's handler returns rather than writes: its code, which
// carries the name and the status each API version answers it with, and its message. It holds no
// version, since the server's error mapping answers it as the version of the request it refuses.
type CodeError struct {
	Code    apicode.Code
	Message string
	// StatusOverride is the status of a code that takes its status from the call
	// (apicode.Code.StatusFromCall), and 0 for any other.
	StatusOverride int
	// RetryAfter is the answer's Retry-After in whole seconds, and 0 for an answer without one.
	RetryAfter int
	// Scope is the OAuth scope that a missing-scope refusal names in its WWW-Authenticate
	// challenge, and empty for any other refusal.
	Scope string
}

func (e *CodeError) Error() string { return e.Message }

// Errorf is a *CodeError of code with the formatted message.
func Errorf(code apicode.Code, format string, args ...any) error {
	return &CodeError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// CodePair is the name and status code answers with at version, and whether that version
// answers it at all. A code whose status is the call's answers with status 0 here.
func CodePair(version int, code apicode.Code) (name string, status int, answered bool) {
	if version == 2 {
		return code.Name(), code.Status(), code.InV2()
	}
	return code.V1Name(), code.V1Status(), code.InV1()
}

// RenderCode is the name and status code answers with at version, for a refusal whose body holds
// more than a code and a message. callStatus is the status of a code that takes its status from the
// call, and 0 for any other. A code the version does not answer, or one given a status it does not
// take (or not given the one it does), renders as INTERNAL 500, and the site that wrote it - the
// first caller outside the refusal writers - is logged, since only the server's own code can be at
// fault.
func RenderCode(version int, code apicode.Code, callStatus int) (string, int) {
	name, status, answered := CodePair(version, code)
	if code.StatusFromCall() {
		status = callStatus
	}
	if !answered || code.StatusFromCall() != (callStatus != 0) {
		slog.Error("dispatch: a refusal was written with a code its API version does not answer",
			"code", code.String(), "version", version, "call_status", callStatus, "site", refusalSite())
		name, status, _ = CodePair(version, apicode.InternalError)
	}
	return name, status
}

// refusalSite is the file and line of the first caller outside the refusal writers, which are
// RenderCode, WriteError and the functions of package api that write or map a refusal for their
// caller.
func refusalSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		switch frame.Function[strings.LastIndex(frame.Function, ".")+1:] {
		case "RenderCode", "WriteError", "renderCode", "writeVersionedError", "writeError", "writeErrorAt", "refusalPair", "writeHandlerError",
			"codeProblem", "versionedProblem", "contextRefusalPair", "handlerProblem", "authenticationProblem", "envoyProblem",
			"brokerLookupProblem", "brokerRefusalProblem", "brokerUnansweredProblem", "ambiguousTargetProblem", "problemFor", "ProblemFor":
		default:
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
