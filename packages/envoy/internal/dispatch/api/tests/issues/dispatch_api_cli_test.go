//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const bodyNotChecked = "dispatch: warning: this server did not check the body for unknown members."

// TestDispatchAPICallsTheV2Routes reads and writes an issue under /api/v2 with the built dispatch command. A write
// with a misspelled member is refused, and the refusal names the member.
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

	patch := func(member string) []string {
		return []string{"--method", "PATCH", "--path", issue, "--body", `{"` + member + `":"` + renamed + `","actor":{"kind":"session","id":"` + apitest.DecidingSession + `"}}`}
	}

	misspelled := apitest.RunDispatchCLI(t, served.URL, append([]string{"api"}, patch("titel")...)...)
	if misspelled.Code == 0 || !strings.Contains(misspelled.Stdout, "INVALID_INPUT: this route does not declare titel, and nothing was written") {
		t.Errorf("a write with a misspelled member is not refused by its name: %s", misspelled)
	}
	var before, read named
	if run := call(&before, "--path", issue); before.Title == renamed {
		t.Errorf("the refused write renamed the issue: %s", run)
	}

	var written struct {
		named
		Recipients json.RawMessage `json:"write_recipients"`
	}
	write := call(&written, patch("title")...)
	if want := (named{rig.Issue, renamed}); written.named != want {
		t.Errorf("the write answers %+v, want %+v: %s", written.named, want, write)
	}
	if len(written.Recipients) == 0 || strings.Contains(write.Stderr, bodyNotChecked) {
		t.Errorf("the write does not name its recipients, or says that the server did not check the body: %s", write)
	}
	if run := call(&read, "--path", issue); read != written.named || strings.Contains(run.Stderr, bodyNotChecked) {
		t.Errorf("the read answers %+v, want %+v and nothing of a check: %s", read, written, run)
	}
}
