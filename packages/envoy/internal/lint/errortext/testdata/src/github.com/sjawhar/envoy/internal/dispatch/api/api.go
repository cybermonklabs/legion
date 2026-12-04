package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/reason"
	"github.com/sjawhar/envoy/internal/texttesthelper"
)

const code = "REFUSED"

func writeError(http.ResponseWriter, *http.Request, string, string)        {}
func writeErrorAt(http.ResponseWriter, *http.Request, string, int, string) {}
func writeVersionedError(http.ResponseWriter, int, string, int, string)    {}
func testHookFailure(int, string, string)                                  {}
func errorf(string, string, ...any)                                        {}

func writes(w http.ResponseWriter, r *http.Request, err error, b bool) {
	writeError(w, r, code, err.Error()) // want `error text in a refusal message`
	errorf(code, "x: %v", err)          // want `error text in a refusal message`
	msg := "a: " + err.Error()
	writeError(w, r, code, msg) // want `error text in a refusal message`
	msg = "fixed"
	if b {
		msg = strings.Join([]string{"a", err.Error()}, ": ")
	}
	writeErrorAt(w, r, code, 400, msg)                                     // want `error text in a refusal message`
	writeVersionedError(w, 1, code, 400, fmt.Errorf("x: %w", err).Error()) // want `error text in a refusal message`
	apirefusal.Render(1, code, err.Error())                                // want `error text in a refusal message`
	apirefusal.WriteAt(w, r, 1, code, 400, err.Error())                    // want `error text in a refusal message`
	testHookFailure(400, code, err.Error())                                // want `error text in a refusal message`
	errorf(code, "%s", reason.Reason(err))                                 // want `error text in a refusal message`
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
	apirefusal.WriteBody(w, r, 1, code, 0, build) // want `error text in a refusal body`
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

func postgres(r *http.Request, err *pgconn.PgError) {
	errorf(code, "detail: %s", err.Detail)                         // want `error text in a refusal message`
	errorf(code, "url already linked: %s", reason.Cut(err.Detail)) // want `error text in a refusal message`
	errorf(code, "%s", texttesthelper.Text(err))                   // want `error text in a refusal message`
	errorf(code, "%s", texttesthelper.Text("metadata"))            // allowed: no error passed to the formatter
	errorf(code, "url already linked: %s", r.URL.String())         // allowed: caller's request URL
	errorf(code, "constraint: %s", err.ConstraintName)             // allowed: Postgres metadata, not its words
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
