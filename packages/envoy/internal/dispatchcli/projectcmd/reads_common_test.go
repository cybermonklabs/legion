package projectcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const readsSession = "0b8f8c1e-1111-4222-8333-444455556666"

func readsRun(t *testing.T, x *cmdtest.Exec, build func() (*cobra.Command, dispatchcli.Command), group string, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	parent := &cobra.Command{Use: group}
	root.AddCommand(parent)
	cmd, leaf := build()
	switch leaf.Declaration.Kind {
	case clikit.Resource, clikit.List, clikit.Composite:
		clikit.AddOutputFlags(cmd)
	}
	parent.AddCommand(cmd)
	cmd.RunE = func(c *cobra.Command, a []string) error {
		x.Cmd = c
		return leaf.Run(c.Context(), x, a)
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	root.SetArgs(append([]string{group, cmd.Name()}, args...))
	return root.ExecuteContext(context.Background())
}

func readsFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "reads", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readsTSText(t *testing.T, key string) string {
	t.Helper()
	var texts map[string]string
	if err := json.Unmarshal(readsFixture(t, "ts_text.json"), &texts); err != nil {
		t.Fatal(err)
	}
	text, ok := texts[key]
	if !ok {
		t.Fatalf("ts_text.json has no %q", key)
	}
	return text
}

func readsRefused(status int, code, detail string) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: status, Code: code, Detail: detail}}}
}

func readsOnlyPrint(t *testing.T, x *cmdtest.Exec) cmdtest.Printed {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want 1: %+v", len(x.Printed), x.Printed)
	}
	return x.Printed[0]
}

func readsRequireText(t *testing.T, x *cmdtest.Exec, want string) cmdtest.Printed {
	t.Helper()
	printed := readsOnlyPrint(t, x)
	if printed.Text != want {
		t.Errorf("text:\n%s\nwant:\n%s", printed.Text, want)
	}
	return printed
}

func readsRequireCalls(t *testing.T, x *cmdtest.Exec, names ...string) {
	t.Helper()
	var got []string
	for _, call := range x.Calls {
		got = append(got, call.Name)
	}
	if !reflect.DeepEqual(got, names) {
		t.Fatalf("calls = %q, want %q", got, names)
	}
}

func readsRequireExit(t *testing.T, x *cmdtest.Exec, err error, exit int, code string) *clikit.CommandError {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want a command error with exit %d", err, exit)
	}
	if failure.Exit != exit || code != "" && failure.Problem.Code != code {
		t.Fatalf("exit %d code %q (%s), want exit %d code %q", failure.Exit, failure.Problem.Code, failure.Problem.Detail, exit, code)
	}
	if len(x.Printed) != 0 {
		t.Errorf("a failure printed a result: %+v", x.Printed)
	}
	return failure
}

func readsRequireUsageWithoutCall(t *testing.T, x *cmdtest.Exec, err error, words ...string) {
	t.Helper()
	failure := readsRequireExit(t, x, err, clikit.BadUsage, "")
	said := failure.Problem.Detail + " " + strings.Join(failure.Problem.Problems, " ")
	for _, word := range words {
		if !strings.Contains(said, word) {
			t.Errorf("refusal %q does not say %q", said, word)
		}
	}
	if len(x.Calls)+len(x.RawCalls) != 0 {
		t.Errorf("a refusal before any request sent %+v", x.Calls)
	}
}

func readsJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("body %s: %v", got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want %s: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("body = %s\nwant %s", got, want)
	}
}
