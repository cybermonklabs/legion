package conflicts_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
			err := refusedStagingPush(t, "pre-receive", "#!/bin/sh\nprintf '%s' "+shellword.Word(row.said)+" >&2\nexit 1\n")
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

// TestAWorkflowsRefusalAfterOtherRuleViolationsIsAWorkflowsRefusal: GitHub lists each rule that a
// push breaks, so its workflows refusal can come after more than 2,048 bytes of other violations:
// as a line of the GH013 list, or as the reason of the `[remote rejected]` line after that list,
// which the origin's proc-receive hook gives as GitHub does. The worker still answers it as a
// WorkflowsRefusedError that names the ref and GitHub's line, or the start of a line that JSON
// makes several times longer, and the client reads that answer whole.
//
// It fails where the worker looks for the refusal only in the start of git's stderr, so the
// refusal comes back as a plain push failure, or where the answer grows past what the client reads.
func TestAWorkflowsRefusalAfterOtherRuleViolationsIsAWorkflowsRefusal(t *testing.T) {
	t.Parallel()
	const timeout = "Unable to determine if workflow can be created or updated due to timeout; `workflows` scope may be required."
	long := "refusing to allow a GitHub App to create or update workflow `.github/workflows/" + strings.Repeat("&", 2000) + ".yaml` without `workflows` permission"
	violations := "error: GH013: Repository rule violations found for refs/heads/" + stagingRef + ".\n" +
		strings.Repeat("- Changes must be made through a pull request.\n", 50)
	pkt := func(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }
	rejects := func(reason string) string {
		report := pkt("version=1") + "0000" + pkt("ng refs/heads/"+stagingRef+" "+reason) + "0000"
		return "#!/bin/sh\nprintf '%s' " + shellword.Word(violations) + " >&2\nprintf '%s' " + shellword.Word(report) + "\ncat >/dev/null\n"
	}
	procReceive := []string{"receive.procReceiveRefs", "refs/heads/"}
	for _, row := range []struct {
		name, hook, script string
		config             []string
		detail             string
		start              bool
	}{
		{"a rule violation", "pre-receive", "#!/bin/sh\nprintf '%s' " + shellword.Word(violations+"- "+timeout+"\n") + " >&2\nexit 1\n", nil, timeout, false},
		{"a rejected ref", "proc-receive", rejects(timeout), procReceive, timeout, false},
		{"a rejected ref of a workflow path JSON makes long", "proc-receive", rejects(long), procReceive, long, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := refusedStagingPush(t, row.hook, row.script, row.config...)
			refused, typed := errors.AsType[*conflicts.WorkflowsRefusedError](err)
			if !typed || refused.Ref != stagingRef {
				t.Fatalf("the workflows refusal after other violations = %#v (%v); want a WorkflowsRefusedError of %s", refused, err, stagingRef)
			}
			if row.start {
				if !strings.HasPrefix(row.detail, refused.Detail) || !strings.HasPrefix(refused.Detail, "refusing to allow a GitHub App to create or update workflow") {
					t.Fatalf("the workflows refusal says %q; want the start of %q", refused.Detail, row.detail)
				}
				return
			}
			if refused.Detail != row.detail {
				t.Fatalf("the workflows refusal says %q; want %q", refused.Detail, row.detail)
			}
		})
	}
}

func refusedStagingPush(t *testing.T, hook, script string, config ...string) error {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	hooks := filepath.Join(o.Repository(), "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(hooks, hook), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if len(config) > 0 {
		o.Git(t, o.Repository(), append([]string{"config"}, config...)...)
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
	return err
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
		{"a rule that quotes a rejection marker", "remote: - Commit message does not match [remote rejected] (" + timeout + ")\n", ""},
		{"a workflow path contains a rejection marker", "remote: refusing to allow a GitHub App to create or update workflow `.github/workflows/[remote rejected].yaml` without `workflows` permission\n", "refusing to allow a GitHub App to create or update workflow `.github/workflows/[remote rejected].yaml` without `workflows` permission"},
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

func workflowsRefusingWorker(t *testing.T, ref, detail string) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "workflows_refused", "ref": ref, "detail": detail})
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// TestStagingClientTypesOnlyWorkflowRefusalsForTheRequestedPush: the client gives a worker's
// workflows refusal as a WorkflowsRefusedError only for a push, of the ref the request pushed, with
// GitHub's words. A refusal of another ref, of no ref, with no words, or of a request that pushes
// nothing is a plain error, so the bot does not end a staging on it.
//
// It fails where such an answer comes back typed, or a refusal of the requested push does not.
func TestStagingClientTypesOnlyWorkflowRefusalsForTheRequestedPush(t *testing.T) {
	t.Parallel()
	detail := "refusing to allow a GitHub App to create or update workflow `.github/workflows/" + strings.Repeat("x", 120) + ".yaml` without `workflows` permission"
	for _, row := range []struct {
		name, responseRef, detail string
		push, wantTyped           bool
	}{
		{"match", stagingRef, detail, true, true},
		{"other ref", stagingRef + "1", detail, true, false},
		{"missing ref", "", detail, true, false},
		{"missing detail", stagingRef, "", true, false},
		{"build only", stagingRef, detail, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := workflowsRefusingWorker(t, row.responseRef, row.detail)
			_, err := client.Stage(t.Context(), conflicts.StageRequest{Push: row.push, Ref: stagingRef})
			refused, typed := errors.AsType[*conflicts.WorkflowsRefusedError](err)
			if err == nil || typed != row.wantTyped {
				t.Fatalf("got %T (%v), want a typed workflow refusal: %t", err, err, row.wantTyped)
			}
			if typed && (refused.Ref != stagingRef || refused.Detail != row.detail) {
				t.Fatalf("got workflow refusal %+v for push %s", refused, stagingRef)
			}
		})
	}
}

// TestATypedWorkflowsRefusalKeepsTheCredentialsOut: a workflows refusal whose words echo the
// request's token or the proxy's password comes back typed, with each replaced by [redacted].
//
// It fails where a typed refusal prints a credential.
func TestATypedWorkflowsRefusalKeepsTheCredentialsOut(t *testing.T) {
	t.Parallel()
	const token = "ghs_workflows_token_apart_0123456789"
	const password = "agent-secrets-placeholder-proxyonly0123456789abcdef"
	client := workflowsRefusingWorker(t, stagingRef, "refusing to allow a GitHub App to create or update workflow with "+token+" through "+password)
	_, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Token: token, Push: true, Ref: stagingRef,
		Proxy: &conflicts.Proxy{URL: "http://agent-secrets:" + password + "@proxy.test:3128", CA: "unread"}})
	refused, typed := errors.AsType[*conflicts.WorkflowsRefusedError](err)
	if !typed {
		t.Fatalf("got %T (%v); want a WorkflowsRefusedError", err, err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), password[:20]) || strings.Count(refused.Detail, "[redacted]") != 2 {
		t.Fatalf("the typed refusal = %q; want both credentials redacted", refused.Detail)
	}
}
