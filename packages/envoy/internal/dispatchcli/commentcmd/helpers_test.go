package commentcmd

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const (
	wholeA  = "01234567-89ab-cdef-0123-456789abcdef"
	wholeB  = "fedcba98-89ab-cdef-0123-456789abcdef"
	session = "11111111-2222-3333-4444-555555555555"
)

type leaf struct {
	cmd *cobra.Command
	c   dispatchcli.Command
}

type recorder struct {
	root   *cobra.Command
	groups map[string]*cobra.Command
	leaves map[string]leaf
}

func (r *recorder) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	if c.Tool != "" {
		cmd.Flags().Bool("dry-run", false, "Print the parsed input")
	}
	parent.AddCommand(cmd)
	r.leaves[cmd.CommandPath()] = leaf{cmd, c}
}

func (r *recorder) Group(name, short string) *cobra.Command {
	if g, ok := r.groups[name]; ok {
		return g
	}
	g := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(g)
	r.groups[name] = g
	return g
}

func (r *recorder) Migrate(...clikit.MigrationRow) {}
func (r *recorder) Program() *clikit.Program       { return nil }
func (r *recorder) Root() *cobra.Command           { return r.root }
func (r *recorder) Frame() dispatchcli.Frame       { return nil }
func (r *recorder) leaf(t *testing.T, path string) leaf {
	t.Helper()
	l, ok := r.leaves[path]
	if !ok {
		t.Fatalf("no leaf %q among %v", path, r.leaves)
	}
	return l
}

func registered() *recorder {
	r := &recorder{root: &cobra.Command{Use: "dispatch"}, groups: map[string]*cobra.Command{}, leaves: map[string]leaf{}}
	Add(r)
	return r
}

func run(t *testing.T, x *cmdtest.Exec, path string, argv ...string) error {
	t.Helper()
	l := registered().leaf(t, path)
	if err := l.cmd.ParseFlags(argv); err != nil {
		t.Fatalf("parse %v: %v", argv, err)
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	x.Cmd = l.cmd
	return l.c.Run(t.Context(), x, l.cmd.Flags().Args())
}

func exitOf(t *testing.T, err error) (int, clikit.Problem) {
	t.Helper()
	var ce *clikit.CommandError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is no command error", err)
	}
	return ce.Exit, ce.Problem
}

func usage(t *testing.T, err error, x *cmdtest.Exec) string {
	t.Helper()
	exit, p := exitOf(t, err)
	if exit != 2 || len(x.Calls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("exit %d, steps %v, printed %d; want a usage refusal before any step", exit, x.Names(), len(x.Printed))
	}
	if len(p.Problems) == 0 {
		return p.Detail
	}
	return p.Problems[0]
}

func printed(t *testing.T, x *cmdtest.Exec) string {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d successes; want 1", len(x.Printed))
	}
	return x.Printed[0].Text
}

func refusal(status int, code, detail string) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: status, Code: code, Detail: detail}}}
}

func remote(t *testing.T, err error) dispatchwire.Problem {
	t.Helper()
	var e *dispatchclient.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is no Dispatch answer", err)
	}
	return e.Problem
}

const nobody = `"write_recipients":{"known":true,"items":[],"event_ids":[]}`
