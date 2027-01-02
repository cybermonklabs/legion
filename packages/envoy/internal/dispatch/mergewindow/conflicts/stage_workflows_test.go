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
// ref and GitHub's line, so the bot can send the push again with that permission. A line that JSON
// makes several times longer, as a workflow path full of ampersands, still comes back typed, with
// the start of GitHub's line. Any other refusal stays the plain push failure it was.
//
// It fails where a workflows refusal comes back as a plain push failure, or another refusal as a
// workflows one.
func TestAStagingPushGitHubRefusesForTheWorkflowsPermissionIsAWorkflowsRefusal(t *testing.T) {
	t.Parallel()
	const timeout = "Unable to determine if workflow can be created or updated due to timeout; `workflows` scope may be required."
	const permission = "refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yaml` without `workflows` permission"
	long := "refusing to allow a GitHub App to create or update workflow `.github/workflows/" + strings.Repeat("&", 300) + ".yaml` without `workflows` permission"
	for _, row := range []struct {
		name, said, detail string
		start              bool
	}{
		{"timeout under a ruleset", "error: GH013: Repository rule violations found for refs/heads/" + stagingRef + ".\n- " + timeout + "\n", timeout, false},
		{"no workflows permission", permission + "\n", permission, false},
		{"a workflow path JSON makes long", long + "\n", long, true},
		{"another rule", "error: GH013: Repository rule violations found for refs/heads/" + stagingRef + ".\n- Cannot create ref due to creations being restricted.\n", "", false},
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
			if !typed || refused.Ref != stagingRef {
				t.Fatalf("the workflows refusal = %#v (%v); want a WorkflowsRefusedError of %s", refused, err, stagingRef)
			}
			if row.start {
				if !strings.HasPrefix(row.detail, refused.Detail) || !strings.HasPrefix(refused.Detail, "refusing to allow a GitHub App to create or update workflow") {
					t.Fatalf("the workflows refusal says %q; want the start of %q", refused.Detail, row.detail)
				}
				return
			}
			if refused.Detail != row.detail {
				t.Fatalf("the workflows refusal = %#v (%v); want a WorkflowsRefusedError of %s saying %q", refused, err, stagingRef, row.detail)
			}
		})
	}
}

// TestTheWorkersWorkflowsRefusalReadsGitHubsAnswers: GitHub gave the workflows refusal of a staging
// push in two forms in production: as a GH013 rule violation, each line of it after `remote:`, on 2
// January 2027, and as the reason of a `[remote rejected]` line on 26 December 2026. Each gives
// GitHub's sentence alone, with no `remote:` prefix, list dash, ref or padding. So does the
// refusal of a token with no workflows permission. A push that a rule refused for another reason is
// no workflows refusal, also where the rule's own words quote part of GitHub's sentence.
//
// It fails where a form of GitHub's refusal is missed, or another refusal is read as one.
func TestTheWorkersWorkflowsRefusalReadsGitHubsAnswers(t *testing.T) {
	t.Parallel()
	const timeout = "Unable to determine if workflow can be created or updated due to timeout; `workflows` scope may be required."
	const permission = "refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yaml` without `workflows` permission"
	for _, row := range []struct {
		name, said, detail string
	}{
		{"a rule violation", "remote: error: GH013: Repository rule violations found for refs/heads/automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1.        \n" +
			"remote: Review all repository rules at https://github.com/cybermonklabs/legion/rules?ref=refs%2Fheads%2Fautomation%2Fmerge-bot%2F01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e%2F1        \n" +
			"remote: \nremote: - " + timeout + "        \n", timeout},
		{"a rejected ref", "To https://github.com/cybermonklabs/legion.git\n" +
			" ! [remote rejected]       5e2ec182f8fa7592338fb21e4e5e8ea4874d1572 -> automation/merge-bot/01a2afae-6647-77e1-be34-074bdf6db9ca/1 (" + timeout + ")\n" +
			"error: failed to push some refs to 'https://github.com/cybermonklabs/legion.git'", timeout},
		{"no workflows permission", " ! [remote rejected] 5e2ec182f8fa7592338fb21e4e5e8ea4874d1572 -> automation/merge-bot/01a2afae-6647-77e1-be34-074bdf6db9ca/1 (" + permission + ")\n", permission},
		{"another rule", "remote: error: GH013: Repository rule violations found for refs/heads/automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1.\n" +
			"remote: - Cannot create ref due to creations being restricted.\n" +
			" ! [remote rejected] 5e2ec182f8fa7592338fb21e4e5e8ea4874d1572 -> automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1 (push declined due to repository rule violations)\n", ""},
		{"a rule that quotes the words", "remote: error: GH013: Repository rule violations found for refs/heads/automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1.\n" +
			"remote: - Commit message must match a given regex: create or update workflow\n" +
			"remote: - Commit author must match: a workflow can be created or updated by the owner\n" +
			" ! [remote rejected] 5e2ec182f8fa7592338fb21e4e5e8ea4874d1572 -> automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1 (push declined due to repository rule violations)\n", ""},
		{"a hook that quotes the words", " ! [remote rejected] 5e2ec182f8fa7592338fb21e4e5e8ea4874d1572 -> automation/merge-bot/01a2d3d8-3ea0-72b4-a12d-451aa0b39d0e/1 (pre-receive hook declined: no one may create or update workflow files here)\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			detail, refused := conflicts.WorkflowsRefusal(&conflicts.GitError{Cause: errors.New("exit status 1"), Message: row.said})
			if refused != (row.detail != "") || detail != row.detail {
				t.Fatalf("refusal = %q, %t; want %q", detail, refused, row.detail)
			}
		})
	}
}
