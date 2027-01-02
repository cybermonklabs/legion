package artifactcmd

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

type groupRegistrar struct {
	dispatchcli.Registrar
	root   *cobra.Command
	groups map[string]*cobra.Command
	leaves map[*cobra.Command]dispatchcli.Command
}

func (r *groupRegistrar) Root() *cobra.Command { return r.root }

func (r *groupRegistrar) Group(name, short string) *cobra.Command {
	if group, ok := r.groups[name]; ok {
		return group
	}
	group := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(group)
	r.groups[name] = group
	return group
}

func (r *groupRegistrar) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	parent.AddCommand(cmd)
	clikit.AddOutputFlags(cmd)
	r.leaves[cmd] = c
}

func (r *groupRegistrar) Migrate(...clikit.MigrationRow) {}

func runLeaf(t *testing.T, x *cmdtest.Exec, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	r := &groupRegistrar{root: root, groups: map[string]*cobra.Command{}, leaves: map[*cobra.Command]dispatchcli.Command{}}
	Add(r)
	cmd, _, err := root.Find(args)
	if err != nil {
		return err
	}
	leaf, ok := r.leaves[cmd]
	if !ok {
		t.Fatalf("%q is not a registered leaf", strings.Join(args, " "))
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return leaf.Run(cmd.Context(), x, args)
	}
	root.SetArgs(args)
	return root.ExecuteContext(context.Background())
}

func requireExit(t *testing.T, err error, exit int, want ...string) *clikit.CommandError {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != exit {
		t.Fatalf("error = %#v (%v), want exit %d", failure, err, exit)
	}
	text := failure.Problem.Code + ": " + failure.Problem.Detail + " " + strings.Join(failure.Problem.Problems, " ")
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Fatalf("problem %q lacks %q", text, w)
		}
	}
	return failure
}

func requireSteps(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := x.Names(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
}

func requireNothingSent(t *testing.T, x *cmdtest.Exec) {
	t.Helper()
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed) != 0 {
		t.Fatalf("a refusal sent or printed: calls %+v, printed %+v", x.Calls, x.Printed)
	}
}

func bodyJSON(t *testing.T, body any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func reply(body string) cmdtest.Reply { return cmdtest.Reply{Status: 200, Body: []byte(body)} }

func refusal(status int, code string) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: status, Code: code, Detail: code + " refused"}, Outcome: dispatchclient.NotApplied, Sent: true}}
}

func printedText(t *testing.T, x *cmdtest.Exec) string {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want 1", len(x.Printed))
	}
	return x.Printed[0].Text
}
