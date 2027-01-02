package dispatchdaemon

import (
	"net/http"
	"reflect"
	"testing"
)

func TestPlanRegisterSendsCommandUserAgent(t *testing.T) {
	const commandUserAgent = "dispatch/test test-command"
	cli, _, daemon, dispatch := setupClient(t, func(d *daemonFixture, w http.ResponseWriter, r *http.Request, _ int) {
		if got := r.UserAgent(); got != commandUserAgent {
			t.Errorf("daemon write User-Agent = %q, want %q", got, commandUserAgent)
		}
		d.accept(w, r)
	})
	var lookupHeaders []string
	dispatch.answer = func(r *http.Request) (int, string) {
		lookupHeaders = append(lookupHeaders, r.UserAgent())
		switch r.URL.Path {
		case "/api/v2/issues/DSP-1":
			return http.StatusOK, `{"key":"DSP-1","artifacts":[]}`
		case "/api/v1/issues/DSP-1/artifacts":
			return http.StatusOK, `[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md"}]`
		default:
			t.Fatalf("unexpected lookup path %q", r.URL.Path)
			return 0, ""
		}
	}
	_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := []string{commandUserAgent, commandUserAgent}
	if !reflect.DeepEqual(lookupHeaders, wantHeaders) {
		t.Errorf("Dispatch lookup User-Agents = %q, want %q", lookupHeaders, wantHeaders)
	}
	wantCall(t, daemon, planWritePath, basePlanBody+`}`)
}
