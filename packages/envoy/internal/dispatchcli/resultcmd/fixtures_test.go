package resultcmd_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/resultcmd"
	"github.com/spf13/cobra"
)

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

type registrar struct {
	root     *cobra.Command
	program  *clikit.Program
	commands map[string]dispatchcli.Command
	leaves   map[string]*cobra.Command
}

func (r *registrar) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	if c.Tool != "" && cmd.Flags().Lookup("dry-run") == nil {
		cmd.Flags().Bool("dry-run", false, "")
	}
	parent.AddCommand(cmd)
	path := strings.TrimPrefix(cmd.CommandPath(), "dispatch ")
	r.commands[path] = c
	r.leaves[path] = cmd
	r.program.Declare(cmd, c.Declaration)
}

func (r *registrar) Group(name, short string) *cobra.Command {
	for _, child := range r.root.Commands() {
		if child.Name() == name {
			return child
		}
	}
	group := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(group)
	return group
}

func (r *registrar) Migrate(...clikit.MigrationRow)  {}
func (r *registrar) Program() *clikit.Program        { return r.program }
func (r *registrar) Root() *cobra.Command            { return r.root }
func (r *registrar) Frame() dispatchcli.Frame        { return nil }
func (r *registrar) leaf(path string) *cobra.Command { return r.leaves[path] }

func leaf(t *testing.T, path string) (*cobra.Command, dispatchcli.Command) {
	t.Helper()
	root := &cobra.Command{Use: "dispatch"}
	r := &registrar{root: root, program: &clikit.Program{Root: root}, commands: map[string]dispatchcli.Command{}, leaves: map[string]*cobra.Command{}}
	resultcmd.Add(r)
	cmd := r.leaf(path)
	if cmd == nil {
		t.Fatalf("resultcmd.Add registered no leaf %q", path)
	}
	return cmd, r.commands[path]
}

var place = dispatchcli.Origin{Host: "claude", Machine: "box-1", Cwd: "/work/repo", SessionID: "sess-1"}

var actor = &issues.Actor{Kind: "session", ID: "sess-1", Origin: &issues.ActorOrigin{Host: "claude", Machine: "box-1", Cwd: "/work/repo"}}

func run(t *testing.T, path string, x *cmdtest.Exec, args ...string) error {
	t.Helper()
	cmd, command := leaf(t, path)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
		x.Dry = true
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	x.Cmd = cmd
	if x.Place == (dispatchcli.Origin{}) {
		x.Place = place
	}
	return command.Run(context.Background(), x, cmd.Flags().Args())
}

func body(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func reply(t *testing.T, raw string) cmdtest.Reply {
	t.Helper()
	if !json.Valid([]byte(raw)) {
		t.Fatalf("reply %s is not JSON", raw)
	}
	return cmdtest.Reply{Status: http.StatusOK, Body: []byte(raw)}
}

func refused(code, detail string, status int, outcome dispatchclient.Outcome) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Code: code, Detail: detail, Status: status}, Outcome: outcome, Sent: true}}
}

func printed(x *cmdtest.Exec) string {
	var out strings.Builder
	for _, p := range x.Printed {
		out.WriteString(p.Text)
	}
	return out.String()
}

func wantUsage(t *testing.T, x *cmdtest.Exec, err error, detail string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != clikit.BadUsage {
		t.Fatalf("Run() = %v, want a usage refusal (exit 2)", err)
	}
	if said := strings.Join(usage.Problem.Problems, "\n"); !strings.Contains(said, detail) {
		t.Fatalf("refusal %q, want it to hold %q", said, detail)
	}
	if len(x.Calls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("steps %v, stdout %q; want no step and no output", x.Names(), printed(x))
	}
}

func wantExit(t *testing.T, err error, code int) {
	t.Helper()
	var exit dispatchcli.ExitCode
	if !errors.As(err, &exit) || int(exit) != code {
		t.Fatalf("Run() = %v, want exit %d", err, code)
	}
}

func wantSteps(t *testing.T, x *cmdtest.Exec, names ...string) {
	t.Helper()
	if got := x.Names(); !reflect.DeepEqual(got, names) && !(len(got) == 0 && len(names) == 0) {
		t.Fatalf("steps %v, want %v", got, names)
	}
}

func wantBody(t *testing.T, x *cmdtest.Exec, i int, want any) {
	t.Helper()
	got, wanted := body(t, x.Calls[i].In.Body), body(t, want)
	if string(got) != string(wanted) {
		t.Fatalf("step %s body\n got %s\nwant %s", x.Calls[i].Name, got, wanted)
	}
}
