//go:build testhooks

package apirefusal_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestRenderHasNoTrailingNewline(t *testing.T) {
	t.Run("an answered code", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V2, apicode.ParentCycle, "a <b>")
		want, err := json.Marshal(apirefusal.ErrorBody{Code: "ISSUE_CYCLE", Error: "a <b>"})
		if err != nil {
			t.Fatal(err)
		}
		if status != http.StatusConflict || string(body) != string(want) {
			t.Errorf("Render = %d %q, want 409 %q", status, body, want)
		}
		if string(body) != `{"code":"ISSUE_CYCLE","error":"a \u003cb\u003e"}` || strings.HasSuffix(string(body), "\n") {
			t.Errorf("Render's bytes = %q, want json.Marshal's with no trailing newline", body)
		}
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("Render logged %d records for a code the version answers", len(logged))
		}
	})
	t.Run("the v1 name of the code", func(t *testing.T) {
		recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V1, apicode.ParentCycle, "m")
		if status != http.StatusConflict || string(body) != `{"code":"PARENT_INPUT","error":"m"}` {
			t.Errorf("Render = %d %q, want 409 PARENT_INPUT", status, body)
		}
	})
	t.Run("a server code", func(t *testing.T) {
		recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V2, apicode.SigninFailed, "m")
		if status != http.StatusBadGateway || string(body) != `{"code":"SIGNIN_FAILED","error":"m"}` {
			t.Errorf("Render = %d %q, want 502 SIGNIN_FAILED", status, body)
		}
	})
	t.Run("a code the version does not answer", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V1, apicode.NoRoute, "m")
		if status != http.StatusInternalServerError || string(body) != `{"code":"INTERNAL","error":"m"}` {
			t.Errorf("Render = %d %q, want 500 INTERNAL", status, body)
		}
		requireMisuseLog(t, records.Records(), apicode.NoRoute.String(), apirefusal.V1, 0)
	})
	t.Run("a relayed code at the edges of the statuses", func(t *testing.T) {
		records := recordLogs(t)
		for _, test := range []struct {
			status int
			want   string
		}{
			{100, `{"code":"EDGE","error":"m"}`},
			{599, `{"code":"EDGE","error":"m"}`},
			{99, `{"code":"INTERNAL","error":"m"}`},
			{600, `{"code":"INTERNAL","error":"m"}`},
		} {
			status, body := apirefusal.Render(apirefusal.V2, apicode.Relayed("EDGE", test.status), "m")
			wantStatus := test.status
			if test.want == `{"code":"INTERNAL","error":"m"}` {
				wantStatus = http.StatusInternalServerError
			}
			if status != wantStatus || string(body) != test.want {
				t.Errorf("Render of a relayed code at %d = %d %q, want %d %q", test.status, status, body, wantStatus, test.want)
			}
		}
		if logged := records.Records(); len(logged) != 2 {
			t.Errorf("Render logged %d records, want the two lines of the two statuses outside 100 to 599", len(logged))
		}
	})
}

func TestRelayWritesTheBytesItIsGiven(t *testing.T) {
	t.Parallel()
	body := `{"code":"TEST_HOOK_FAILED","error":"m"}`
	got := serve(func(w http.ResponseWriter, _ *http.Request) {
		apirefusal.Relay(w, http.StatusBadGateway, []byte(body))
	})
	requireAnswer(t, got, http.StatusBadGateway, body)
}
