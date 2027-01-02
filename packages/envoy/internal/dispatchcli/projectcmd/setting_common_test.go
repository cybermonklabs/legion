package projectcmd

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const settingActorJSON = `{"kind":"session","id":"config-cli-session","origin":{"host":"omp","machine":"test-machine","cwd":"/work/home"}}`

var settingPlace = dispatchcli.Origin{SessionID: "config-cli-session", Host: "omp", Machine: "test-machine", Cwd: "/work/home"}

func runSetting(t *testing.T, x *cmdtest.Exec, l leaf, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	group := &cobra.Command{Use: "setting"}
	root.AddCommand(group)
	cmd, c := l()
	group.AddCommand(cmd)
	clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return c.Run(cmd.Context(), x, args)
	}
	root.SetArgs(append([]string{"setting"}, args...))
	return root.ExecuteContext(context.Background())
}

func requireSettingUsage(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != clikit.BadUsage || !strings.Contains(usage.Problem.Detail+" "+strings.Join(usage.Problem.Problems, " "), want) {
		t.Errorf("error = %#v, want exit 2 that says %q", err, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed)+x.SessionReads != 0 {
		t.Errorf("the refusal sent %v, printed %d results and read the session %d times", x.Names(), len(x.Printed), x.SessionReads)
	}
}

func requireUnknownOutcome(t *testing.T, x *cmdtest.Exec, err error, wants ...string) {
	t.Helper()
	var text string
	var remote *dispatchclient.Error
	var command *clikit.CommandError
	switch {
	case errors.As(err, &remote) && remote.Outcome == dispatchclient.Unknown && remote.Sent:
		text = remote.Problem.Detail
	case errors.As(err, &command) && command.Exit == 75:
		text = command.Problem.Detail
	default:
		t.Fatalf("error = %#v, want a write whose outcome is unknown", err)
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("detail %q does not say %q", text, want)
		}
	}
	if len(x.Printed) != 0 {
		t.Errorf("printed %+v beside a failure", x.Printed)
	}
}

func settingProblem(err error) string {
	var remote *dispatchclient.Error
	if errors.As(err, &remote) {
		return remote.Problem.Code + ": " + remote.Problem.Detail
	}
	var command *clikit.CommandError
	if errors.As(err, &command) {
		return command.Problem.Code + ": " + command.Problem.Detail + " " + strings.Join(command.Problem.Problems, " ")
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

func settingRefusal(code, detail string, status int) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Code: code, Detail: detail, Error: detail, Status: status}}}
}

func settingPage(items ...any) cmdtest.Reply {
	if items == nil {
		items = []any{}
	}
	return cmdtest.JSON(map[string]any{"items": items, "total": len(items), "limit": 200, "offset": 0})
}

func requireJSON(t *testing.T, got any, want string) {
	t.Helper()
	var data []byte
	switch v := got.(type) {
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		var err error
		if data, err = json.Marshal(v); err != nil {
			t.Fatalf("encode %#v: %v", got, err)
		}
	}
	var have, expected any
	if err := json.Unmarshal(data, &have); err != nil {
		t.Fatalf("%q is not JSON: %v", data, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("want %q is not JSON: %v", want, err)
	}
	if !reflect.DeepEqual(have, expected) {
		t.Errorf("JSON = %s, want %s", data, want)
	}
}

func requireIndentedText(t *testing.T, text, want string) {
	t.Helper()
	requireJSON(t, text, want)
	if !strings.HasSuffix(text, "\n") || (strings.ContainsAny(want, "{[") && !strings.Contains(text, "\n  ")) {
		t.Errorf("text %q is not JSON indented by 2 spaces with a final line break", text)
	}
}

func TestSettingLeavesPassTheProgramCheck(t *testing.T) {
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{}, tools.All(), func(r dispatchcli.Registrar) {
		group := r.Group("setting", "List, show, set and remove settings.")
		for _, l := range []leaf{settingList, settingView, settingSet, settingDelete} {
			cmd, c := l()
			r.Add(group, cmd, c)
		}
	})
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
}
