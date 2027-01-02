package projectcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

var projectTestOrigin = dispatchcli.Origin{SessionID: "session-1", Machine: "box-1", Cwd: "/workspace"}

func runProjectLeaf(t *testing.T, x *cmdtest.Exec, l leaf, args ...string) error {
	t.Helper()
	cmd, c := l()
	if cmd.Flags().Lookup("dry-run") == nil {
		cmd.Flags().Bool("dry-run", false, "")
	}
	clikit.AddOutputFlags(cmd)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return c.Run(cmd.Context(), x, args)
	}
	cmd.SetArgs(args)
	return cmd.ExecuteContext(context.Background())
}

func projectBodyOf(t *testing.T, call cmdtest.Call) map[string]any {
	t.Helper()
	data, err := json.Marshal(call.In.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("step %s sent a body that is not a JSON object: %s", call.Name, data)
	}
	return body
}

func requireProjectUsage(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != clikit.BadUsage {
		t.Fatalf("error = %v, want a usage refusal with exit 2", err)
	}
	if text := usage.Problem.Detail + " " + strings.Join(usage.Problem.Problems, " "); !strings.Contains(text, want) {
		t.Errorf("refusal %q does not name %q", text, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed) != 0 {
		t.Errorf("the refusal sent %d steps and printed %d results, want none", len(x.Calls)+len(x.RawCalls), len(x.Printed))
	}
}

func requireOnePrinted(t *testing.T, x *cmdtest.Exec) cmdtest.Printed {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want 1", len(x.Printed))
	}
	return x.Printed[0]
}

func requireActor(t *testing.T, body map[string]any) {
	t.Helper()
	actor, _ := body["actor"].(map[string]any)
	if actor["kind"] != "session" || actor["id"] != "session-1" {
		t.Errorf("actor = %v, want the acting session session-1", body["actor"])
	}
}
