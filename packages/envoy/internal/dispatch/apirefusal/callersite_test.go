package apirefusal_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// writeError is a forwarder of this package's, which it registers (Forwards), so the walk passes
// it when it names the site of a refusal.
func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code) {
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
}

// Error shares its short name with net/http's Error, which this package registers as a forwarder
// too, and is no forwarder itself, so the site of its refusal is its own line, which it answers.
func Error(w http.ResponseWriter, r *http.Request, code apicode.Code) (line int) {
	_, _, line, _ = runtime.Caller(0)
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
	return line + 1
}

// frameWriter keeps the frame the walk answers when a status is written to it. Its WriteHeader is
// a forwarder this package registers, so that frame is the one the walk answers for whatever wrote
// the status.
type frameWriter struct {
	http.ResponseWriter
	frame runtime.Frame
}

func (w *frameWriter) WriteHeader(status int) {
	w.frame, _ = apirefusal.CallerFrame()
	w.ResponseWriter.WriteHeader(status)
}

func init() { apirefusal.Forwards(writeError, http.Error, (*frameWriter).WriteHeader) }

// A refusal's site is the caller of a forwarder its package registered, and the line of a function
// that only shares a registered forwarder's short name, in another package.
func TestARefusalsSiteIsTheCallerOutsideTheWriters(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	records := recordLogs(t)
	_, file, line, _ := runtime.Caller(0)
	writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
	lookalike := Error(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
	logged := records.Records()
	if len(logged) != 2 {
		t.Fatalf("the writer logged %d records, want two", len(logged))
	}
	for i, want := range []struct {
		line    int
		meaning string
	}{
		{line + 1, "the call of the registered forwarder"},
		{lookalike, "the write inside the function that only shares a forwarder's short name"},
	} {
		if site, wantSite := attrsOf(logged[i])["site"].String(), fmt.Sprintf("%s:%d", file, want.line); site != wantSite {
			t.Errorf("site of record %d = %q, want %s, %q", i, site, want.meaning, wantSite)
		}
	}
	_, _, here, _ := runtime.Caller(0)
	if site, wantSite := apirefusal.CallerSite(), fmt.Sprintf("%s:%d", file, here+1); site != wantSite {
		t.Errorf("CallerSite = %q, want this test's line that calls it, %q", site, wantSite)
	}
}

// The registry Forwards writes is read by the whole name the runtime gives a function: the walk
// passes each function a package registered, of that package or another, and answers the frame of
// a function of another package that only shares a registered forwarder's short name.
func TestARegisteredFunctionIsAForwarder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind  string
		write func(http.ResponseWriter, *http.Request)
		// answered is the function whose frame the walk answers, nil where it is write's own.
		answered any
	}{
		{"a function of this package it registered", func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.NotFound) }, nil},
		{"a function of another package it registered", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "m", http.StatusNotFound) }, nil},
		{"a function that only shares a registered forwarder's short name", func(w http.ResponseWriter, r *http.Request) { Error(w, r, apicode.NotFound) }, Error},
	} {
		w := &frameWriter{ResponseWriter: httptest.NewRecorder()}
		row.write(w, httptest.NewRequest(http.MethodGet, "/", nil))
		answered := row.answered
		if answered == nil {
			answered = row.write
		}
		if got, want := w.frame.Function, runtime.FuncForPC(reflect.ValueOf(answered).Pointer()).Name(); got != want {
			t.Errorf("%s: the walk answers the frame of %q, want %q", row.kind, got, want)
		}
	}
}
