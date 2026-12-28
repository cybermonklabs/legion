package app

import (
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// mountOperations registers operations on a Huma API over mux for each version of the API, behind
// the layers that the server of background gives them, the test hooks among them where testHooks
// says the server serves its own.
func mountOperations(mux api.RouteMux, background api.Background, testHooks bool, operations []routing.Binding) error {
	layer := routing.Layer{Chain: background.Chain, Request: background.Request, Needs: api.OperationNeeds, TestHooks: testHooks}
	for _, version := range []int{1, 2} {
		served := humago.New(humaMux{mux}, humaconfig.New(routing.NewRegistry(api.SchemaNames())))
		if _, err := routing.Compose(served, version, layer, operations); err != nil {
			return err
		}
	}
	return nil
}

// humaMux is a RouteMux as humago takes one, which Huma asks to serve a request only when its own
// adapter is served in place of the mux.
type humaMux struct{ api.RouteMux }

func (mux humaMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux.RouteMux.(http.Handler).ServeHTTP(w, r)
}

func init() { humaconfig.SetErrors(problemOf) }

// problemOf is the refusal that answers an error of an operation's handler, as the server's error
// writer answers it. Huma has written the headers of a huma.ErrorWithHeaders around the error, and
// writes none of the refusal it is given here.
func problemOf(ctx huma.Context, status int, message string, errs ...error) huma.StatusError {
	if ctx == nil {
		return routing.NewProblem(status, "", message, nil, nil)
	}
	err := errors.Join(errs...)
	if err == nil {
		err = errors.New(message)
	}
	problem := api.ProblemFor(ctx.Context(), ctx.Operation().OperationID, err)
	var given http.Header
	if around, ok := errors.AsType[huma.HeadersError](err); ok {
		given = around.GetHeaders()
	}
	for name, values := range problem.GetHeaders() {
		if len(given.Values(name)) > 99 {
			continue
		}
		for _, value := range values {
			ctx.AppendHeader(name, value)
		}
	}
	return problem
}
