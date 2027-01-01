//go:build testhooks

package rest_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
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
				handler := accesslog.HandlerOn("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					got = http.NewResponseController(w).Flush()
				}), nil, nil, nil)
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
			name: "requestkit.drainingWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := requestkit.NewDrainingWriterForTest(requestkit.DrainingWriterFieldsForTest{ResponseWriter: inner, Body: requestkit.NewDrainedBodyForTest(requestkit.DrainedBodyFieldsForTest{Ended: true})})
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.typedWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &requestkit.TypedWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.compressingWriter (uncompressed)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &requestkit.CompressingWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.compressingWriter (gzipped)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &requestkit.CompressingWriterForTest{ResponseWriter: inner}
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
			name: "usecases.callerWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &usecases.CallerWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.successorWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := requestkit.NewSuccessorWriterForTest(requestkit.SuccessorWriterFieldsForTest{ResponseWriter: inner, Linked: true})
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.taggingWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &requestkit.TaggingWriterForTest{ResponseWriter: inner}
				w.Header().Set("Content-Type", "text/event-stream")
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.InvocationRefusalWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "requestkit.InvocationRefusalWriter (holding a refusal)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &requestkit.InvocationRefusalWriterForTest{ResponseWriter: inner}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				if _, err := w.Write([]byte(`{"code":"KEY_REUSED"}`)); err != nil {
					t.Fatalf("write the refusal: %v", err)
				}
				if !requestkit.InvocationRefusalWriterHoldingForTest(w) {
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
