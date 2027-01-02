package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

const lostErrorMessage = "internal server error"

// WriteError answers err as the server's error writer does (Request.ErrorWriter), for a handler
// outside package api that writes its own answers. A request that reached its handler outside the
// server's chain has no such writer: its error is answered 500 INTERNAL, whatever it is, and logged
// by its type alone, since its text can hold a document's.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	if request, ok := RequestOf(r.Context()); ok && request.ErrorWriter != nil {
		request.ErrorWriter(w, r, err)
		return
	}
	site := ""
	if _, file, line, known := runtime.Caller(1); known {
		site = file + ":" + strconv.Itoa(line)
	}
	slog.Error("dispatch: a handler's error reached no error writer of its server",
		"method", r.Method, "route", r.Pattern, "error_type", fmt.Sprintf("%T", err), "site", site)
	WriteJSON(w, apicode.InternalError.Status(), lostErrorBody())
}

// ProblemFor is the refusal that answers err where a typed handler returned it, with the status,
// headers and body that the server's writer answers it with. Huma asks for it (the process's error
// constructor, humaconfig.SetErrors) once the handler has returned: operation, the operation's ID,
// stands in for the handler as the error line's site, and ctx carries the server whose request it
// is, in its request value. An error on a context that carries none is answered 500 INTERNAL,
// whatever it is, and logged by its type alone, as WriteError does.
func ProblemFor(ctx context.Context, operation string, err error) *Problem {
	if request, ok := RequestOf(ctx); ok && request.Problem != nil {
		return request.Problem(ctx, operation, err)
	}
	slog.Error("dispatch: an operation's error reached no error mapping of its server",
		"error_type", fmt.Sprintf("%T", err), "site", operation)
	body := lostErrorBody()
	return NewProblem(apicode.InternalError.Status(), body.Code, body.Error, body, nil)
}

// ErrorOf is the process's error constructor (humaconfig.SetErrors): the refusal that answers an
// error of an operation's handler, as ProblemFor maps it, and status and message alone where ctx is
// nil, as when Huma registers an operation. An error before the handler has begun is Huma's own refusal
// of the request. One fault of it goes out, and the same one for two equal requests: Huma's own order is
// that of Go's maps. No text of Huma's decides the refusal, and what a decoder says of a value stays
// here, since it can name a Go type. Huma writes the headers of a huma.ErrorWithHeaders
// around the error and none of the refusal it is given here, so ErrorOf adds the refusal's own to
// ctx, each that the handler did not name itself.
func ErrorOf(ctx huma.Context, status int, message string, errs ...error) huma.StatusError {
	if ctx == nil {
		return NewProblem(status, "", message, nil, nil)
	}
	err := errors.Join(errs...)
	if err == nil {
		err = errors.New(message)
	}
	if request, ok := RequestOf(ctx.Context()); ok {
		request.MarkRefused()
		if request.read != nil && !request.handling && status < http.StatusInternalServerError {
			err = request.read.refusal(request.Raw, err, errs)
		}
	}
	err = coded(err)
	problem := ProblemFor(ctx.Context(), ctx.Operation().OperationID, err)
	var given http.Header
	if around, ok := errors.AsType[huma.HeadersError](err); ok {
		given = around.GetHeaders()
	}
	for name, values := range problem.GetHeaders() {
		if len(given.Values(name)) > 0 {
			continue
		}
		for _, value := range values {
			ctx.AppendHeader(name, value)
		}
	}
	return problem
}

// coded is err, and a fault of the server in the place of a refusal that Huma's own constructor made,
// such as huma.Error400BadRequest, which has no code of the API and no body.
func coded(err error) error {
	if refusal, made := errors.AsType[*Problem](err); made && refusal.code == "" {
		return fmt.Errorf("the operation answered an error that Huma made, %d %q, which has no code of the API", refusal.status, refusal.message)
	}
	return err
}

func lostErrorBody() refusalform.ErrorBody {
	return refusalform.ErrorBody{Code: apicode.InternalError.Name(), Error: lostErrorMessage}
}
