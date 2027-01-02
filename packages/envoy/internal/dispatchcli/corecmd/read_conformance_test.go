package corecmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func TestMain(m *testing.M) {
	if os.Getenv("DISPATCH_TEST_READ_LEAVES") != "1" {
		os.Exit(m.Run())
	}
	stdio := dispatchcli.Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	decls := []tools.Declaration{readToolDeclaration(), searchToolDeclaration(), relatedToolDeclaration()}
	os.Exit(dispatchcli.Main(os.Args[1:], os.Getenv, stdio, decls, func(r dispatchcli.Registrar) {
		addRead(r)
		addSearch(r)
		addRelated(r)
	}))
}

func TestReadLeafConformance(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	clitest.Scripts(t, binary, testscript.Params{
		Dir: filepath.Join("testdata", "script"),
		Setup: func(env *testscript.Env) error {
			env.Setenv("DISPATCH_TEST_READ_LEAVES", "1")
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"dispatch-exit": dispatchScriptExit},
	})
}

func dispatchScriptExit(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use dispatch-exit STATUS ARGS...")
	}
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	got := 0
	if err := ts.Exec(ts.Getenv("CLI_BINARY"), args[1:]...); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			ts.Fatalf("execute dispatch: %v", err)
		}
		got = exit.ExitCode()
	}
	if got != want {
		ts.Fatalf("dispatch %v exited %d, want %d", args[1:], got, want)
	}
}
