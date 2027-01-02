package conflicts_test

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

// TestAStagingPushGitHubRefusesForTheWorkflowsPermissionIsAWorkflowsRefusal: GitHub refuses the
// push of a commit whose workflow files differ from the default branch's where the token has no
// workflows permission, and, under a ruleset, also where it cannot tell in time whether the token
// may write them. The worker answers each such refusal as a WorkflowsRefusedError that names the
// ref and GitHub's line, so the bot can send the push again with that permission. Any other
// refusal stays the plain push failure it was.
//
// It fails where a workflows refusal comes back as a plain push failure, or another refusal as a
// workflows one.
func TestAStagingPushGitHubRefusesForTheWorkflowsPermissionIsAWorkflowsRefusal(t *testing.T) {
	t.Parallel()
	const timeout = "Unable to determine if workflow can be created or updated due to timeout; `workflows` scope may be required."
	const permission = "refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yaml` without `workflows` permission"
	for _, row := range []struct {
		name, said, detail string
	}{
		{"timeout under a ruleset", "error: GH013: Repository rule violations found for refs/heads/" + stagingRef + ".\n- " + timeout + "\n", timeout},
		{"no workflows permission", permission + "\n", permission},
		{"another rule", "error: GH013: Repository rule violations found for refs/heads/" + stagingRef + ".\n- Cannot create ref due to creations being restricted.\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			o := mergewindowtest.NewOrigin(t)
			hooks := filepath.Join(o.Repository(), "hooks")
			if err := os.MkdirAll(hooks, 0o700); err != nil {
				t.Fatal(err)
			}
			hook := "#!/bin/sh\nprintf '%s' " + shellword.Word(row.said) + " >&2\nexit 1\n"
			if err := testexec.WriteFile(filepath.Join(hooks, "pre-receive"), []byte(hook), 0o700); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
			defer server.Close()
			client := conflicts.NewClient(server.URL, server.Client())
			req := conflicts.StageRequest{Repo: "o/r", Base: o.SHA("main"), Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}}}
			built, err := client.Stage(t.Context(), req)
			if err != nil || built.SHA == "" || built.Conflict != nil {
				t.Fatalf("staging build = %+v, %v", built, err)
			}
			req.Push, req.Ref, req.ExpectSHA = true, stagingRef, built.SHA
			answer, err := client.Stage(t.Context(), req)
			if err == nil || answer.Pushed {
				t.Fatalf("the push GitHub refused = %+v, %v; want its refusal", answer, err)
			}
			refused, typed := errors.AsType[*conflicts.WorkflowsRefusedError](err)
			if row.detail == "" {
				if typed || !strings.Contains(err.Error(), "push staging ref "+stagingRef) {
					t.Fatalf("another refusal = %v (typed %t); want the plain push failure", err, typed)
				}
				return
			}
			if !typed || refused.Ref != stagingRef || refused.Detail != row.detail {
				t.Fatalf("the workflows refusal = %#v (%v); want a WorkflowsRefusedError of %s saying %q", refused, err, stagingRef, row.detail)
			}
		})
	}
}
