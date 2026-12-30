package api

import (
	"bytes"
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type decodedWriteSchemaKey struct{}

func decodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(decodedWriteSchemaKey{}).(bool)
	return held
}

var _ routing.JSONWriter = (*schemaAnswer)(nil)

type schemaAnswer struct {
	request   http.ResponseWriter
	header    http.Header
	status    int
	body      bytes.Buffer
	json      any
	holdsJSON bool
}

func (answer *schemaAnswer) Header() http.Header { return answer.header }

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *schemaAnswer) Unwrap() http.ResponseWriter { return answer.request }

func (answer *schemaAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *schemaAnswer) Write(body []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(body)
}

func (answer *schemaAnswer) WriteJSON(status int, body any) {
	if answer.status != 0 {
		return
	}
	answer.status, answer.json, answer.holdsJSON = status, body, true
}

func underDecodedWriteSchema[T any](s *server, w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request) T) T {
	type attempted struct {
		answer *schemaAnswer
		value  T
	}
	made, err := docs.UnderTransactionSchema(r.Context(), func(ctx context.Context) (attempted, error) {
		answer := &schemaAnswer{request: w, header: w.Header().Clone()}
		ctx = context.WithValue(ctx, decodedWriteSchemaKey{}, true)
		value := step(answer, r.WithContext(ctx))
		if s.decodedWriteStepped != nil {
			s.decodedWriteStepped()
		}
		return attempted{answer: answer, value: value}, nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		var zero T
		return zero
	}
	for name := range w.Header() {
		delete(w.Header(), name)
	}
	for name, values := range made.answer.header {
		w.Header()[name] = values
	}
	if made.answer.holdsJSON {
		WriteJSON(w, made.answer.status, made.answer.json)
	} else if made.answer.status != 0 {
		w.WriteHeader(made.answer.status)
		_, _ = w.Write(made.answer.body.Bytes())
	}
	return made.value
}

func (s *server) underDecodedWriteSchema(w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request)) {
	underDecodedWriteSchema(s, w, r, func(w http.ResponseWriter, r *http.Request) struct{} {
		step(w, r)
		return struct{}{}
	})
}

func underBackgroundWriteSchema(ctx context.Context, step func(context.Context) error) error {
	_, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, step(ctx)
	})
	return err
}
