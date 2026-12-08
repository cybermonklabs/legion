package cijobs

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDispatchUploadsUseTheDocumentTokenAndDownloadsUseTheVersion(t *testing.T) {
	t.Parallel()
	var commands []Command
	d := DispatchUploader{Issue: "ISSUE-1", Dir: t.TempDir(), Run: func(_ context.Context, c Command) Output {
		commands = append(commands, c)
		if c.Args[0] == "api" {
			if strings.HasSuffix(c.Args[len(c.Args)-1], "/artifacts") {
				return Output{Stdout: []byte(`[{"name":"state.json","slug":"state-json","kind":"file","versions":[{"number":7,"token":"sha256:example-token"}]}]`)}
			}
			return Output{Stdout: []byte("saved-state-bytes")}
		}
		if c.Args[0] == "artifact" {
			return Output{}
		}
		return Output{ExitCode: 1, Stderr: []byte("unexpected prose read")}
	}}
	if err := d.Put(t.Context(), "state.json", "/example/state.json", true); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || !reflect.DeepEqual(commands[0].Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts"}) || !strings.Contains(strings.Join(commands[1].Args, " "), `--force --precondition-json {"document":"sha256:example-token"}`) {
		t.Fatalf("replacement commands %q", commandArguments(commands))
	}
	commands = nil
	b, err := d.Get(t.Context(), "state.json")
	if err != nil || string(b) != "saved-state-bytes" || len(commands) != 2 || !reflect.DeepEqual(commands[1].Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts/state-json/versions/7"}) {
		t.Fatalf("download bytes=%q commands=%q err=%v", b, commandArguments(commands), err)
	}
}
func TestDispatchMissingArtifactIsNotAnEmptySuccessfulDownload(t *testing.T) {
	t.Parallel()
	d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
		if strings.HasSuffix(c.Args[len(c.Args)-1], "/artifacts") {
			return Output{Stdout: []byte(`[]`)}
		}
		return Output{Stdout: []byte(`{"key":"ISSUE-1"}`)}
	}}
	if _, err := d.Get(t.Context(), "state.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing artifact: %v", err)
	}
	d.Run = func(context.Context, Command) Output {
		return Output{ExitCode: 1, Stderr: []byte("UNAUTHENTICATED"), Err: errors.New("exit 1")}
	}
	if _, err := d.Get(t.Context(), "state.json"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("authorization failure treated as empty: %v", err)
	}
}

func commandArguments(commands []Command) [][]string {
	args := make([][]string, 0, len(commands))
	for _, command := range commands {
		args = append(args, command.Args)
	}
	return args
}
