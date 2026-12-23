package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/reason"
	"github.com/sjawhar/envoy/internal/dispatch/refuse"
	"github.com/sjawhar/envoy/internal/texttesthelper"
)

const code = "REFUSED"

func writeError(http.ResponseWriter, *http.Request, apicode.Code, string)        {}
func writeErrorAt(http.ResponseWriter, *http.Request, apicode.Code, int, string) {}
func writeHandlerError(http.ResponseWriter, *http.Request, error)                {}
func testHookFailure(apicode.Code, string)                                       {}

// writeBody is the shared body writer at the form the request's route answers.
func writeBody(w http.ResponseWriter, r *http.Request, c apicode.Code, callStatus int, build func(string) any) {
	apirefusal.WriteBody(w, r, apirefusal.V1, c, callStatus, build)
}

// apiError is the refusal a handler returns, which writeHandlerError writes.
type apiError struct {
	code    apicode.Code
	message string
	scope   string
}

func (e *apiError) Error() string { return e.message }

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

// missingScope builds the refusal a handler returns from its message, as missingScopeError does:
// a call to it is checked as a call to errorf is.
func missingScope(scope, message string) *apiError {
	return &apiError{code: apicode.Refused, message: message, scope: scope}
}

func literals(w http.ResponseWriter, r *http.Request, err error) {
	writeHandlerError(w, r, &apiError{code: code, message: err.Error()})          // want `error text in a refusal message`
	writeHandlerError(w, r, &apiError{code, "failed: " + err.Error(), ""})        // want `error text in a refusal message`
	writeHandlerError(w, r, &apiError{code: code, message: "fixed"})              // allowed: a fixed message
	writeHandlerError(w, r, missingScope("write", err.Error()))                   // want `error text in a refusal message`
	writeHandlerError(w, r, missingScope("write", "the write needs scope write")) // allowed: a fixed message
}

// A message stored into an apiError after its literal is judged as the literal's message field is.
func laterMessages(w http.ResponseWriter, r *http.Request, err error) {
	refused := &apiError{code: code, message: "fixed"}
	refused.message = err.Error() // want `error text in a refusal message`
	writeHandlerError(w, r, refused)
	hinted := errorf(code, "the query is too long")
	hinted.message += "; shorten it" // allowed: a constant hint
	writeHandlerError(w, r, hinted)
}

func writes(w http.ResponseWriter, r *http.Request, err error, b bool) {
	writeError(w, r, code, err.Error())                 // want `error text in a refusal message`
	writeHandlerError(w, r, errorf(code, "x: %v", err)) // want `error text in a refusal message`
	msg := "a: " + err.Error()
	writeError(w, r, code, msg) // want `error text in a refusal message`
	msg = "fixed"
	if b {
		msg = strings.Join([]string{"a", err.Error()}, ": ")
	}
	writeErrorAt(w, r, code, 400, msg)                                       // want `error text in a refusal message`
	apirefusal.WriteAt(w, r, 1, code, 400, fmt.Errorf("x: %w", err).Error()) // want `error text in a refusal message`
	apirefusal.Render(1, code, err.Error())                                  // want `error text in a refusal message`
	apirefusal.WriteAt(w, r, 1, code, 400, err.Error())                      // want `error text in a refusal message`
	testHookFailure(code, err.Error())                                       // want `error text in a refusal message`
	writeHandlerError(w, r, errorf(code, "%s", reason.Reason(err)))          // want `error text in a refusal message`
}

type badBody struct{ Code, Error string }
type conflict struct{}

func (conflict) Error() string { return "conflict" }

func builders(w http.ResponseWriter, r *http.Request, err error, conflict conflict) {
	apirefusal.WriteBody(w, r, 1, code, 0, func(name string) any { // want `error text in a refusal body`
		return badBody{Code: name, Error: conflict.Error()}
	})
	apirefusal.WriteBody(w, r, 1, code, 0, func(name string) any { // want `error text in a refusal body`
		return map[string]any{"code": name, "error": err.Error()}
	})
	apirefusal.WriteBody(w, r, 1, code, 0, namedBuilder) // want `error text in a refusal body`
	message := fmt.Sprintf("failure: %s", err)
	build := func(name string) any { return badBody{Code: name, Error: message} }
	apirefusal.WriteBody(w, r, 1, code, 0, build)    // want `error text in a refusal body`
	writeBody(w, r, code, 0, func(name string) any { // want `error text in a refusal body`
		return badBody{Code: name, Error: err.Error()}
	})
	writeBody(w, r, code, 0, func(name string) any { // allowed: a fixed message
		return badBody{Code: name, Error: "fixed"}
	})
}

func namedBuilder(name string) any { return badBody{name, conflict{}.Error()} }

type brokerRefusalV2 struct{ Code, Error, AnswerID, ApproveURL string }

func broker(w http.ResponseWriter, r *http.Request, upstream *cipher.Error) {
	var body brokerRefusalV2
	_ = json.Unmarshal(upstream.Body, &body)
	msg := "broker rejected: " + body.Error
	apirefusal.WriteBody(w, r, 1, code, 0, func(name string) any { // want `error text in a refusal body`
		return brokerRefusalV2{name, msg, body.AnswerID, body.ApproveURL}
	})
	apirefusal.WriteBody(w, r, 1, code, 0, func(string) any { // allowed: only admitted metadata and a fixed message
		return brokerRefusalV2{body.Code, "broker rejected", body.AnswerID, body.ApproveURL}
	})
	writeError(w, r, code, string(upstream.Body)) // want `error text in a refusal message`
}

func github(w http.ResponseWriter, r *http.Request, status *githubapp.StatusError, rate *githubapp.RateLimitError) {
	apirefusal.Write(w, r, 1, code, status.Body)                                     // want `error text in a refusal message`
	apirefusal.Write(w, r, 1, code, status.Message())                                // want `error text in a refusal message`
	apirefusal.Write(w, r, 1, code, rate.Body)                                       // want `error text in a refusal message`
	apirefusal.Write(w, r, 1, code, rate.Message())                                  // want `error text in a refusal message`
	apirefusal.Write(w, r, 1, code, fmt.Sprintf("GitHub status: %d", status.Status)) // allowed: numeric status
}

func postgres(w http.ResponseWriter, r *http.Request, err *pgconn.PgError) {
	writeHandlerError(w, r, errorf(code, "detail: %s", err.Detail))                         // want `error text in a refusal message`
	writeHandlerError(w, r, errorf(code, "url already linked: %s", reason.Cut(err.Detail))) // want `error text in a refusal message`
	writeHandlerError(w, r, errorf(code, "%s", texttesthelper.Text(err)))                   // want `error text in a refusal message`
	writeHandlerError(w, r, errorf(code, "%s", texttesthelper.Text("metadata")))            // allowed: no error passed to the formatter
	writeHandlerError(w, r, errorf(code, "url already linked: %s", r.URL.String()))         // allowed: caller's request URL
	writeHandlerError(w, r, errorf(code, "constraint: %s", err.ConstraintName))             // allowed: Postgres metadata, not its words
}

func logs(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error, status int) {
	slog.Warn("failed", "error", err) // want `error text in a refusal log`
	if err != nil {
		slog.Error("failed", "error", err.Error()) // want `error text in a refusal log`
	}
	logger.Warn("failed", "error", err)                                                       // want `error text in a refusal log`
	slog.LogAttrs(r.Context(), slog.LevelError, "failed", slog.Any("error", err))             // want `error text in a refusal log`
	slog.Warn("failed", "type", fmt.Sprintf("%T", err), "status", status, "site", "api.logs") // allowed: structured fields
	writeError(w, r, code, "fixed")
}

func nonRefusalLog(w http.ResponseWriter, r *http.Request, err error, refuse bool) {
	if refuse {
		writeError(w, r, code, "fixed")
		return
	}
	slog.Warn("background error", "error", err) // allowed: not a refusal log
}

func capturedMessage(err error) http.HandlerFunc {
	message := err.Error()
	return func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, code, message) // want `error text in a refusal message`
	}
}

// unavailable passes its message to the shared writer: a call to it is checked as a call to the
// shared writer is, whatever package the caller is in.
func unavailable(w http.ResponseWriter, r *http.Request, msg string) {
	apirefusal.Write(w, r, apirefusal.V1, code, msg)
}

// rejected passes its detail to a wrapper, which makes it a wrapper too.
func rejected(w http.ResponseWriter, r *http.Request, detail string) {
	unavailable(w, r, "rejected: "+detail)
}

// fixedRefusal gives the writer a message of its own, so no call to it can carry a caller's text.
func fixedRefusal(w http.ResponseWriter, r *http.Request, err error) {
	unavailable(w, r, "fixed")
	slog.Warn("failed", "type", fmt.Sprintf("%T", err)) // allowed: structured fields
}

type refuser struct{}

func (refuser) refuse(w http.ResponseWriter, r *http.Request, prefix, msg string) {
	writeError(w, r, code, prefix+msg)
}

// refuseCode takes the refusal's code from its parameters as well as its message.
func refuseCode(w http.ResponseWriter, r *http.Request, c apicode.Code, msg string) {
	writeError(w, r, c, msg)
}

func refuseFormat(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	unavailable(w, r, fmt.Sprintf(format, args...))
}

// refuseCandidates puts its message in a body, as writeAmbiguousTarget does.
func refuseCandidates(w http.ResponseWriter, r *http.Request, message string, candidates []string) {
	apirefusal.WriteBody(w, r, apirefusal.V1, code, 0, func(name string) any {
		return badBody{Code: name, Error: message + fmt.Sprint(candidates)}
	})
}

func wrappers(w http.ResponseWriter, r *http.Request, err error) {
	unavailable(w, r, err.Error())                             // want `error text in a refusal message`
	unavailable(w, r, "failed: "+err.Error())                  // want `error text in a refusal message`
	unavailable(w, r, "fixed")                                 // allowed: a fixed message
	rejected(w, r, err.Error())                                // want `error text in a refusal message`
	rejected(w, r, "no access")                                // allowed: a fixed message
	refuser{}.refuse(w, r, "prefix: ", err.Error())            // want `error text in a refusal message`
	refuser{}.refuse(w, r, "prefix: ", "fixed")                // allowed: a fixed message
	refuseCode(w, r, code, err.Error())                        // want `error text in a refusal message`
	refuseFormat(w, r, "failed: %v", err)                      // want `error text in a refusal message`
	refuseFormat(w, r, "failed: %d", 3)                        // allowed: no error passed to the formatter
	refuseCandidates(w, r, err.Error(), nil)                   // want `error text in a refusal message`
	refuseCandidates(w, r, "fixed", []string{"a"})             // allowed: a fixed message
	refuse.Refuse(w, r, err.Error())                           // want `error text in a refusal message`
	refuse.Reject(w, r, err.Error())                           // want `error text in a refusal message`
	refuse.Refuse(w, r, "fixed")                               // allowed: a fixed message
	refuse.Fixed(w, r)                                         // allowed: the message is its own
	unavailable(w, r, fmt.Sprintf("status %d", http.StatusOK)) // allowed: numeric status
}

func wrapperLogs(w http.ResponseWriter, r *http.Request, err error) {
	slog.Warn("failed", "error", err) // want `error text in a refusal log`
	unavailable(w, r, "fixed")
}
