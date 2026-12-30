//go:build testhooks

package rest_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type failingFlushWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w *failingFlushWriter) FlushError() error { return w.err }

// TestEveryFlushingWriterPassesTheFlushErrorUp verifies that a failing inner FlushError reaches
// http.NewResponseController(w).Flush() through each ResponseWriter wrapper of
// internal/dispatch. Each writer that flushes has a FlushError and gets a case here.
func TestEveryFlushingWriterPassesTheFlushErrorUp(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("flush failed on the connection")
	cases := []struct {
		name  string
		flush func(t *testing.T, inner *failingFlushWriter) error
	}{
		{
			name: "accesslog.recorder",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				var got error
				req := httptest.NewRequest(http.MethodGet, "/test", nil)
				handler := accesslog.Handler("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					got = http.NewResponseController(w).Flush()
				}), nil)
				func() {
					defer func() {
						if r := recover(); r != nil && r != http.ErrAbortHandler {
							panic(r)
						}
					}()
					handler.ServeHTTP(inner, req)
				}()
				return got
			},
		},
		{
			name: "api.pastAnswer",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{ResponseWriter: inner, Route: "GET /test", Cut: asof.Cut{}})
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.drainingWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := api.NewDrainingWriterForTest(api.DrainingWriterFieldsForTest{ResponseWriter: inner, Body: api.NewDrainedBodyForTest(api.DrainedBodyFieldsForTest{Ended: true})})
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.typedWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &api.TypedWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.compressingWriter (uncompressed)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &api.CompressingWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.compressingWriter (gzipped)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &api.CompressingWriterForTest{ResponseWriter: inner}
				w.Header().Set("Content-Type", "application/json")
				payload := make([]byte, core.CompressibleMinimumForTest+64)
				for i := range payload {
					payload[i] = 'a'
				}
				if _, err := w.Write(payload); err != nil {
					t.Fatalf("write compressible payload: %v", err)
				}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.successorWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := api.NewSuccessorWriterForTest(api.SuccessorWriterFieldsForTest{ResponseWriter: inner, Linked: true})
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "core.actorAnswer (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := core.NewActorAnswerForTest(inner, httptest.NewRequest(http.MethodGet, "/test", nil))
				w.Header().Set("Content-Type", "text/event-stream")
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.taggingWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &api.TaggingWriterForTest{ResponseWriter: inner}
				w.Header().Set("Content-Type", "text/event-stream")
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.invocationRefusalWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &api.InvocationRefusalWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.invocationRefusalWriter (holding a refusal)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &api.InvocationRefusalWriterForTest{ResponseWriter: inner}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				if _, err := w.Write([]byte(`{"code":"KEY_REUSED"}`)); err != nil {
					t.Fatalf("write the refusal: %v", err)
				}
				if !api.InvocationRefusalWriterHoldingForTest(w) {
					t.Fatal("the refusal is not held before the flush")
				}
				return http.NewResponseController(w).Flush()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := &failingFlushWriter{ResponseRecorder: httptest.NewRecorder(), err: sentinel}
			got := tc.flush(t, inner)
			if !errors.Is(got, sentinel) {
				t.Fatalf("%s: http.NewResponseController(w).Flush() = %v, want %v", tc.name, got, sentinel)
			}
		})
	}
}
