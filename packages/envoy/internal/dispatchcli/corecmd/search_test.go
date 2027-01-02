package corecmd

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

type leafRegistrar struct {
	dispatchcli.Registrar
	root    *cobra.Command
	command dispatchcli.Command
}

func (r *leafRegistrar) Root() *cobra.Command { return r.root }

func (r *leafRegistrar) Migrate(...clikit.MigrationRow) {}

func (r *leafRegistrar) Add(parent, command *cobra.Command, leaf dispatchcli.Command) {
	parent.AddCommand(command)
	clikit.AddOutputFlags(command)
	r.command = leaf
}

func runReadLeaf(t *testing.T, x *cmdtest.Exec, add func(dispatchcli.Registrar), args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	r := &leafRegistrar{root: root}
	add(r)
	command, _, err := root.Find(args)
	if err != nil {
		return err
	}
	if command == root || r.command.Run == nil {
		return errors.New("command is not registered")
	}
	command.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return r.command.Run(cmd.Context(), x, args)
	}
	root.SetArgs(args)
	return root.ExecuteContext(context.Background())
}

func requireUsageWithoutCall(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != 2 || !strings.Contains(usage.Problem.Detail+" "+strings.Join(usage.Problem.Problems, " "), want) {
		t.Errorf("error = %#v, want exit 2 mentioning %q", usage, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed)+x.SessionReads != 0 {
		t.Errorf("refusal produced requests, identity reads or output: %+v", x)
	}
}

func TestSearchQueryForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"words", []string{"cache", "miss"}},
		{"query flag", []string{"--query", "cache miss"}},
		{"stdin", []string{"--query-file", "-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Files: map[string][]byte{"-": []byte("cache miss")}, Replies: map[string][]cmdtest.Reply{
				"search-result": {{Body: []byte(`{"items":[],"total":0,"reachable":0,"limit":20,"offset":0,"took_ms":7,"query":{},"filters":{"project":["DSP"]}}`)}},
			}}
			err := runReadLeaf(t, x, addSearch, append([]string{"search"}, append(tc.args, "--project", "DSP")...)...)
			if err != nil {
				t.Fatal(err)
			}
			want := url.Values{"q": {"cache miss"}, "project": {"DSP"}, "limit": {"20"}}
			if len(x.Calls) != 1 || !reflect.DeepEqual(x.Calls[0].In.Query, want) || len(x.RawCalls) != 0 {
				t.Fatalf("requests = %+v, want one search with %v", x.Calls, want)
			}
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.List || !strings.Contains(x.Printed[0].Text, "cache miss") {
				t.Fatalf("output = %+v, want list output for both words", x.Printed)
			}
		})
	}
}

func TestSearchRefusesInlineStdinPath(t *testing.T) {
	for _, path := range []string{"/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"} {
		for _, dryRun := range [][]string{nil, {"--dry-run"}} {
			x := &cmdtest.Exec{}
			err := runReadLeaf(t, x, addSearch, append([]string{"search", "--query", path}, dryRun...)...)
			requireUsageWithoutCall(t, x, err, "--query-file -")
		}
	}
}

func TestSearchAtCutUsesHistoricalRoute(t *testing.T) {
	const cut = "2026-10-01T08:00:00Z"
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"search-result-at-cut": {{Body: []byte(`{"results":[{"id":"DSP-2","kind":"issue","owner":{"kind":"issue","key":"DSP-2","status":"todo","title":"Cache miss"},"snippet":"An old cache miss","href":"/issues/DSP-2"}],"total":1,"reachable":1,"limit":20,"offset":0,"query":{},"filters":{}}`)}},
	}}
	err := runReadLeaf(t, x, addSearch, "search", "cache", "miss", "--as-of", cut)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 1 || x.Calls[0].Name != "search-result-at-cut" || x.Calls[0].In.Query.Get("as_of") != cut {
		t.Fatalf("calls = %+v, want only the historical search request with %s", x.Calls, cut)
	}
	if len(x.Printed) != 1 || !strings.Contains(x.Printed[0].Text, "An old cache miss") {
		t.Fatalf("output = %+v, want the historical search hit", x.Printed)
	}
}
