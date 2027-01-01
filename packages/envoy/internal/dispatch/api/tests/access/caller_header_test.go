package access_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/callerheadertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
)

func TestARefusalThatNamesItsCallerIsCachedByItsMethod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		method, own string
		status      int
		want        string
	}{
		{method: http.MethodGet, status: http.StatusNotFound, want: "private, no-store"},
		{method: http.MethodHead, status: http.StatusNotFound, want: "private, no-store"},
		{method: http.MethodPost, status: http.StatusBadRequest, want: "private, no-cache"},
		{method: http.MethodPatch, status: http.StatusConflict, want: "private, no-cache"},
		{method: http.MethodPut, status: http.StatusConflict, want: "private, no-cache"},
		{method: http.MethodDelete, status: http.StatusForbidden, want: "private, no-cache"},
		{method: http.MethodPost, own: "no-store", status: http.StatusBadRequest, want: "no-store"},
		{method: http.MethodPost, own: "private, max-age=60", status: http.StatusBadRequest, want: "private, no-cache"},
		{method: http.MethodGet, status: http.StatusOK, want: "private, no-cache"},
	} {
		t.Run(row.method+" "+http.StatusText(row.status)+" "+row.own, func(t *testing.T) {
			t.Parallel()
			answer := httptest.NewRecorder()
			usecases.NameCaller(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				core.HoldSignedInPerson(r.Context(), "alice")
				if row.own != "" {
					w.Header().Set("Cache-Control", row.own)
				}
				w.WriteHeader(row.status)
			}))(answer, httptest.NewRequest(row.method, "/api/v1/widgets", nil))
			if named := answer.Header().Get(callerheadertest.Header); named == "" {
				t.Fatal("the answer names no caller, so its cache policy is not the one under test")
			}
			if got := answer.Header().Get("Cache-Control"); got != row.want {
				t.Errorf("Cache-Control %q, want %q", got, row.want)
			}
		})
	}
}
