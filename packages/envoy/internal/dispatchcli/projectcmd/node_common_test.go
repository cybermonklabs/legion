package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const (
	testRequirement      = "dispatch://requirement/01234567-0000-4000-8000-000000000001"
	testOtherRequirement = "dispatch://requirement/01234567-0000-4000-8000-000000000002"
	testCheck            = "dispatch://check/01234567-0000-4000-8000-000000000002"
	testNewCheck         = "dispatch://check/01234567-0000-4000-8000-000000000001"
	testAsk              = "dispatch://DSP-1/ask/01234567-0000-4000-8000-000000000001"
	testConstraint       = "dispatch://constraint/01234567-0000-4000-8000-000000000004"
	testActor            = `{"id":"session-1","kind":"session","origin":{"cwd":"/workspace","host":"omp","machine":"test-machine","session_title":"Record the command surface"}}`
	testProposed         = "State: proposed. It waits for a person to accept it in the Conversation tab of DSP-1."
	testRequirementKinds = "dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, dispatch://KEY/message/<id> or dispatch://constraint/<uuid>"
)

func nodeExec(replies ...cmdtest.Reply) *cmdtest.Exec {
	return &cmdtest.Exec{
		Place:   dispatchcli.Origin{Host: "omp", Machine: "test-machine", Cwd: "/workspace", SessionID: "session-1", SessionTitle: "Record the command surface"},
		Replies: map[string][]cmdtest.Reply{"apply-node-operation": replies},
		Files:   map[string][]byte{},
		Env:     map[string]string{},
	}
}

func nodesAnswer(nodes ...[3]string) cmdtest.Reply {
	rows := make([]map[string]string, 0, len(nodes))
	for _, node := range nodes {
		rows = append(rows, map[string]string{"address": node[0], "state": node[1], "revision": node[2]})
	}
	return cmdtest.JSON(map[string]any{"nodes": rows})
}

func runNode(t *testing.T, x *cmdtest.Exec, l leaf, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	group := &cobra.Command{Use: "group"}
	cmd, command := l()
	group.AddCommand(cmd)
	root.AddCommand(group)
	clikit.AddOutputFlags(cmd)
	cmd.RunE = func(c *cobra.Command, operands []string) error {
		x.Cmd = c
		return command.Run(c.Context(), x, operands)
	}
	root.SetArgs(append([]string{"group", cmd.Name()}, args...))
	return root.ExecuteContext(context.Background())
}

func canonicalJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(decoded); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b.String())
}

func requireNodeBody(t *testing.T, x *cmdtest.Exec, key, ops string) {
	t.Helper()
	var writes []cmdtest.Call
	for _, call := range x.Calls {
		if call.Name == "apply-node-operation" {
			writes = append(writes, call)
		}
	}
	if len(writes) != 1 {
		t.Fatalf("steps %v, want one apply-node-operation", x.Names())
	}
	if got := writes[0].In.Path["key"]; got != key {
		t.Errorf("the write names issue %q, want %q", got, key)
	}
	if got, want := canonicalJSON(t, writes[0].In.Body), `{"actor":`+testActor+`,"ops":`+ops+`}`; got != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}
}

func requireNodeText(t *testing.T, x *cmdtest.Exec, lines ...string) {
	t.Helper()
	want := strings.Join(lines, "\n") + "\n"
	if len(x.Printed) != 1 || x.Printed[0].Text != want {
		t.Fatalf("printed %+v, want one result with text %q", x.Printed, want)
	}
}

func requireNodeRefusal(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != clikit.BadUsage {
		t.Fatalf("error = %v, want exit 2", err)
	}
	if said := usage.Problem.Detail + "\n" + strings.Join(usage.Problem.Problems, "\n"); !strings.Contains(said, want) {
		t.Errorf("refusal %q does not say %q", said, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed)+x.SessionReads != 0 {
		t.Errorf("the refusal sent %v, printed %d results and read the session %d times", x.Names(), len(x.Printed), x.SessionReads)
	}
}

func requireNodeDryRun(t *testing.T, x *cmdtest.Exec, want string) {
	t.Helper()
	if len(x.Calls)+len(x.RawCalls)+x.SessionReads != 0 {
		t.Errorf("the dry run sent %v and read the session %d times", x.Names(), x.SessionReads)
	}
	if len(x.Printed) != 1 || x.Printed[0].Text != want+"\n" {
		t.Fatalf("printed %+v, want\n%s", x.Printed, want)
	}
	if got := canonicalJSON(t, json.RawMessage(x.Printed[0].Body)); got != canonicalJSON(t, json.RawMessage(want)) {
		t.Errorf("--json of the dry run = %s, want %s", x.Printed[0].Body, want)
	}
}

func dispatchRefusal(code string, status int) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{
		Problem: dispatchwire.Problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code, Detail: "Dispatch refused the write."},
		Outcome: dispatchclient.NotApplied, Sent: true,
	}}
}

func requireNodeHint(t *testing.T, x *cmdtest.Exec, err error, code, hint string) {
	t.Helper()
	var refused *dispatchclient.Error
	if !errors.As(err, &refused) || refused.Problem.Code != code {
		t.Fatalf("error = %#v, want Dispatch's %s", err, code)
	}
	if refused.Problem.Hint != hint {
		t.Errorf("hint = %q, want %q", refused.Problem.Hint, hint)
	}
	if len(x.Printed) != 0 {
		t.Errorf("printed %+v on a refusal", x.Printed)
	}
}

func TestNodeIssueFromLegionIssue(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testCheck, "gone", "41"}))
	x.Env["LEGION_ISSUE"] = "DSP-1"
	if err := runNode(t, x, checkDelete, testCheck); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"node":"`+testCheck+`","op":"delete"}]`)
	requireNodeText(t, x, testCheck, "State: gone.", "Revision: 41")
}

func TestNodeIssueResolvedFromAnExternalReference(t *testing.T) {
	for _, tc := range []struct{ name, flag, env, repo, ref string }{
		{name: "--issue", flag: " Acme/API.git#4", ref: "acme/api#4"},
		{name: "LEGION_ISSUE reference", env: "Acme/API#4", ref: "acme/api#4"},
		{name: "LEGION_ISSUE number in a repository", env: "4", repo: "acme/api", ref: "acme/api#4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec(nodesAnswer([3]string{testCheck, "proposed", "42"}))
			x.Replies["resolve-issue"] = []cmdtest.Reply{cmdtest.JSON(map[string]any{"items": []map[string]string{{"key": "DSP-1"}}, "total": 1})}
			x.Env["LEGION_ISSUE"] = tc.env
			x.Repo = tc.repo
			args := []string{testCheck}
			if tc.flag != "" {
				args = append(args, "--issue", tc.flag)
			}
			if err := runNode(t, x, checkDelete, args...); err != nil {
				t.Fatal(err)
			}
			if names := x.Names(); len(names) != 2 || names[0] != "resolve-issue" {
				t.Fatalf("steps %v, want resolve-issue then the write", names)
			}
			if query := x.Calls[0].In.Query; len(query) != 1 || query.Get("ref") != tc.ref {
				t.Errorf("resolve query = %v, want ref=%s alone", query, tc.ref)
			}
			requireNodeBody(t, x, "DSP-1", `[{"node":"`+testCheck+`","op":"delete"}]`)
			requireNodeText(t, x, testCheck, "State: proposed. It waits for a person to accept it in the Conversation tab of "+tc.ref+".", "Revision: 42")
		})
	}
}

func TestNodeExternalReferenceThatNamesNoOneIssue(t *testing.T) {
	for _, tc := range []struct {
		name, code, detail string
		status             int
		keys               []string
	}{
		{name: "no issue", code: "ISSUE_NOT_FOUND", status: 404, detail: "no Dispatch issue is linked to acme/api#4"},
		{name: "two issues", code: "AMBIGUOUS_ISSUE_REF", status: 400, keys: []string{"DSP-2", "DSP-1"},
			detail: `external issue reference "acme/api#4" is linked to multiple Dispatch issues: DSP-1, DSP-2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			items := []map[string]string{}
			for _, key := range tc.keys {
				items = append(items, map[string]string{"key": key})
			}
			x.Replies["resolve-issue"] = []cmdtest.Reply{cmdtest.JSON(map[string]any{"items": items, "total": len(items)})}
			err := runNode(t, x, checkDelete, testCheck, "--issue", "acme/api#4")
			var failed *clikit.CommandError
			if !errors.As(err, &failed) || failed.Exit != clikit.Failed || failed.Problem.Code != tc.code || failed.Problem.Status != tc.status || !strings.Contains(failed.Problem.Detail, tc.detail) {
				t.Fatalf("error = %#v, want exit 1 with %s %d saying %q", err, tc.code, tc.status, tc.detail)
			}
			if names := x.Names(); len(names) != 1 || names[0] != "resolve-issue" || len(x.Printed) != 0 {
				t.Fatalf("steps %v and %d results, want the resolve alone", names, len(x.Printed))
			}
		})
	}
}

func TestNodeIssueRefusals(t *testing.T) {
	for _, tc := range []struct{ name, env, want string }{
		{name: "none", want: "issue is required; supply issue or set LEGION_ISSUE"},
		{name: "LEGION_ISSUE of another shape", env: "dsp one", want: "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"},
		{name: "LEGION_ISSUE number outside a repository", env: "4", want: "issue is required; LEGION_ISSUE needs a GitHub repository in cwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			x.Env["LEGION_ISSUE"] = tc.env
			requireNodeRefusal(t, x, runNode(t, x, checkDelete, testCheck), tc.want)
		})
	}
}

func TestNodeWriteRecipientsLine(t *testing.T) {
	x := nodeExec(cmdtest.Reply{Status: http.StatusOK, Body: []byte(`{"nodes":[{"address":"` + testCheck + `","state":"gone","revision":"41"}],"write_recipients":{"known":true,"items":[],"event_ids":[]}}`)})
	if err := runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	requireNodeText(t, x, testCheck, "State: gone.", "Revision: 41", "Recipients: nobody.")
}

func TestNodeAnswerOfNoNodeFails(t *testing.T) {
	x := nodeExec(cmdtest.JSON(map[string]any{"nodes": []any{}}))
	err := runNode(t, x, statementDelete, testRequirement, "--issue", "DSP-1")
	var failed *clikit.CommandError
	if !errors.As(err, &failed) || failed.Exit != clikit.Failed || !strings.Contains(failed.Problem.Detail, "Dispatch answered no requirement for the write") {
		t.Fatalf("error = %#v, want exit 1 saying Dispatch answered no requirement", err)
	}
	if len(x.Printed) != 0 {
		t.Fatalf("printed %+v", x.Printed)
	}
}

func TestNodeRefusalNotFromDispatchGetsNoNextStep(t *testing.T) {
	x := nodeExec(cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "NODE_GONE", Detail: "no byte went out"}, Outcome: dispatchclient.NotApplied}})
	err := runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1")
	var refused *dispatchclient.Error
	if !errors.As(err, &refused) || refused.Problem.Hint != "" {
		t.Fatalf("error = %#v, want the failure with no next step", err)
	}
}
