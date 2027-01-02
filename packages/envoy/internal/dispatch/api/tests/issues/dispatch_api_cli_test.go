//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const bodyNotChecked = "dispatch: warning: this server did not check the body for unknown members."

// TestDispatchAPICallsTheV2Routes reads and writes an issue under /api/v2 with the built dispatch command.
func TestDispatchAPICallsTheV2Routes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	served := httptest.NewServer(rig.Handler)
	defer served.Close()
	call := func(answer any, args ...string) apitest.CliRun {
		t.Helper()
		run := apitest.RunDispatchCLI(t, served.URL, append([]string{"api"}, args...)...)
		if err := json.Unmarshal([]byte(run.Stdout), answer); run.Code != 0 || err != nil {
			t.Fatalf("dispatch api %s answers no JSON: %v: %s", strings.Join(args, " "), err, run)
		}
		return run
	}
	const renamed = "The command renamed this issue"
	issue := "/api/v2/issues/" + rig.Issue
	type named struct{ Key, Title string }

	var written, read named
	write := call(&written, "--method", "PATCH", "--path", issue, "--body", `{"title":"`+renamed+`","actor":{"kind":"session","id":"`+apitest.DecidingSession+`"}}`)
	if want := (named{rig.Issue, renamed}); written != want {
		t.Errorf("the write answers %+v, want %+v: %s", written, want, write)
	}
	if strings.Count(write.Stderr, bodyNotChecked) != 1 {
		t.Errorf("the write does not say once that the server did not check the body: %s", write)
	}
	if run := call(&read, "--path", issue); read != written || strings.Contains(run.Stderr, bodyNotChecked) {
		t.Errorf("the read answers %+v, want %+v and nothing of a check: %s", read, written, run)
	}

	var index struct {
		Items []struct{ Method, Path string }
	}
	call(&index, "--path", "/api/v2")
	if !slices.Contains(index.Items, struct{ Method, Path string }{"PATCH", "/api/v2/issues/{key}"}) {
		t.Errorf("the index of /api/v2 lists %d routes and not the one that the write called", len(index.Items))
	}
}
