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

// writeError is a forwarder of this package's, which it registers (Forwards), so the writer skips
// it when it names the site of a refusal.
func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code) {
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
}

// NotFound shares its short name with net/http's NotFound, which this package registers as a
// forwarder too, and is no forwarder itself, so the site of its refusal is its own line, which it
// answers.
func NotFound(w http.ResponseWriter, r *http.Request, code apicode.Code) (line int) {
	_, _, line, _ = runtime.Caller(0)
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
	return line + 1
}

func init() { apirefusal.Forwards(writeError, http.NotFound) }

// A refusal's site is the caller of a forwarder its package registered, and the line of a function
// that only shares a registered forwarder's short name, in another package.
func TestARefusalsSiteIsTheCallerOutsideTheWriters(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	records := recordLogs(t)
	_, file, line, _ := runtime.Caller(0)
	writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
	lookalike := NotFound(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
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

// The registry Forwards writes is read by the whole name the runtime gives a function: each
// function a package registered is a forwarder, and a function of another package that only
// shares a registered forwarder's short name is none.
func TestARegisteredFunctionIsAForwarder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind       string
		function   any
		registered bool
	}{
		{"a function of this package it registered", writeError, true},
		{"a function of another package it registered", http.NotFound, true},
		{"a function that only shares a registered forwarder's short name", NotFound, false},
		{"a function no package registered", apirefusal.Write, false},
	} {
		name := runtime.FuncForPC(reflect.ValueOf(row.function).Pointer()).Name()
		if got := apirefusal.IsForwarder(name); got != row.registered {
			t.Errorf("%s: IsForwarder(%q) = %v, want %v", row.kind, name, got, row.registered)
		}
	}
}
