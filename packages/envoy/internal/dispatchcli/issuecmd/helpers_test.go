package issuecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const linkBase = "https://dispatch.example"

type leafRegistrar struct {
	dispatchcli.Registrar
	root   *cobra.Command
	leaves map[*cobra.Command]dispatchcli.Command
}

func (r *leafRegistrar) Root() *cobra.Command { return r.root }

func (r *leafRegistrar) Group(name, short string) *cobra.Command {
	for _, child := range r.root.Commands() {
		if child.Name() == name {
			return child
		}
	}
	group := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(group)
	return group
}

func (r *leafRegistrar) Add(parent, cmd *cobra.Command, leaf dispatchcli.Command) {
	parent.AddCommand(cmd)
	clikit.AddOutputFlags(cmd)
	r.leaves[cmd] = leaf
}

func registered() *leafRegistrar {
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	r := &leafRegistrar{root: root, leaves: map[*cobra.Command]dispatchcli.Command{}}
	Add(r)
	return r
}

func leafOf(t *testing.T, args ...string) (*cobra.Command, dispatchcli.Command) {
	t.Helper()
	r := registered()
	command, _, err := r.root.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	leaf, ok := r.leaves[command]
	if !ok {
		t.Fatalf("dispatch %s is not registered", strings.Join(args, " "))
	}
	return command, leaf
}

func runLeaf(t *testing.T, x *cmdtest.Exec, args ...string) error {
	t.Helper()
	return runLeafFrom(t, x, nil, args...)
}

type originRefused struct {
	*cmdtest.Exec
	err error
}

func (x originRefused) Origin(context.Context) (dispatchcli.Origin, error) {
	return dispatchcli.Origin{}, x.err
}

func runLeafFrom(t *testing.T, x *cmdtest.Exec, originErr error, args ...string) error {
	t.Helper()
	var exec dispatchcli.Exec = x
	if originErr != nil {
		exec = originRefused{Exec: x, err: originErr}
	}
	r := registered()
	command, _, err := r.root.Find(args)
	if err != nil {
		return err
	}
	leaf, ok := r.leaves[command]
	if !ok {
		return errors.New("command is not registered")
	}
	if x.LinkBase == "" {
		x.LinkBase = linkBase
	}
	command.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return leaf.Run(cmd.Context(), exec, args)
	}
	r.root.SetArgs(args)
	err = r.root.ExecuteContext(context.Background())
	requireDeclared(t, command, leaf, x)
	return err
}

func declarationOf(t *testing.T, command *cobra.Command, leaf dispatchcli.Command) tools.Declaration {
	t.Helper()
	decl, ok := tools.Lookup(leaf.Tool)
	if !ok {
		t.Fatalf("%s names tool %q, which has no declaration", command.CommandPath(), leaf.Tool)
	}
	path := strings.Fields(command.CommandPath())[1:]
	for _, candidate := range tools.All() {
		for _, form := range candidate.Commands {
			if len(form.Targets) == 0 || !slices.Equal(form.Path, path) {
				continue
			}
			match := true
			for _, target := range form.Targets {
				flag := command.Flags().Lookup(strings.TrimPrefix(target, "--"))
				match = match && flag != nil && flag.Changed
			}
			if match {
				decl = candidate
			}
		}
	}
	return decl
}

func requireDeclared(t *testing.T, command *cobra.Command, leaf dispatchcli.Command, x *cmdtest.Exec) {
	t.Helper()
	for _, problem := range undeclared(t, declarationOf(t, command, leaf), x.Calls) {
		t.Errorf("%s: %s", command.CommandPath(), problem)
	}
}

func undeclared(t *testing.T, decl tools.Declaration, calls []cmdtest.Call) []string {
	t.Helper()
	var problems []string
	for _, call := range calls {
		i := slices.IndexFunc(decl.Steps, func(step tools.Step) bool { return step.Name == call.Name })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("sent step %q, which %s does not declare", call.Name, decl.Tool))
			continue
		}
		route := decl.Steps[i].Route
		for _, key := range slices.Sorted(maps.Keys(call.In.Query)) {
			if !slices.Contains(route.QueryKeys, key) {
				problems = append(problems, fmt.Sprintf("step %s of %s sent query key %q; the declaration lists %v", call.Name, decl.Tool, key, route.QueryKeys))
			}
		}
		for _, member := range bodyMembers(t, call.In.Body) {
			if !slices.Contains(route.BodyMembers, member) {
				problems = append(problems, fmt.Sprintf("step %s of %s sent body member %q; the declaration lists %v", call.Name, decl.Tool, member, route.BodyMembers))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(call.In.Path)) {
			if !strings.Contains(route.Path, "{"+name+"}") {
				problems = append(problems, fmt.Sprintf("step %s of %s filled path parameter %q, which %s lacks", call.Name, decl.Tool, name, route.Path))
			}
		}
	}
	return problems
}

func bodyMembers(t *testing.T, body any) []string {
	t.Helper()
	if body == nil {
		return nil
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("body %#v: %v", body, err)
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(members))
}

func requireUsageWithoutCall(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != 2 || !strings.Contains(usage.Problem.Detail+" "+strings.Join(usage.Problem.Problems, " "), want) {
		t.Errorf("error = %#v, want exit 2 mentioning %q", err, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Errorf("refusal produced requests or output: calls %v, printed %+v", x.Names(), x.Printed)
	}
}

func requireFailure(t *testing.T, err error, code, detail string) *clikit.CommandError {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != 1 || failure.Problem.Code != code || !strings.Contains(failure.Problem.Detail, detail) {
		t.Fatalf("error = %#v, want exit 1 with code %s and detail containing %q", err, code, detail)
	}
	return failure
}

func requireNames(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := x.Names(); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
}

func requireBody(t *testing.T, got any, want string) {
	t.Helper()
	sent, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(sent, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("bad want %s: %v", want, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("body = %s, want %s", sent, want)
	}
}

func printedText(t *testing.T, x *cmdtest.Exec) string {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one: %+v", len(x.Printed), x.Printed)
	}
	return strings.TrimSuffix(x.Printed[0].Text, "\n")
}

func compactJSON(t *testing.T, b []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
	return out.String()
}

const placeActor = `{"kind":"session","id":"ses-1","origin":{"host":"omp","machine":"box","cwd":"/work"}}`

var place = dispatchcli.Origin{Host: "omp", Machine: "box", Cwd: "/work", SessionID: "ses-1"}
