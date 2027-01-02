package resultcmd_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestRetractSetsTheStateAndPrintsWhoRetractedIt(t *testing.T) {
	t.Parallel()
	answer := `{"id":"res-1","retracted":{"actor":{"kind":"user","id":"ann@example.com","act":{"token_name":"ci\u0007"}},"created_at":"2027-01-02T12:00:00Z","reason":"The run checked the wrong commit"},"write_recipients":{"known":false,"items":[],"event_ids":[]}}`
	x := &cmdtest.Exec{Files: map[string][]byte{"-": []byte("The run checked the wrong commit")}, Replies: map[string][]cmdtest.Reply{"set-result-state": {reply(t, answer)}}}
	if err := run(t, "result retract", x, "res-1", "--reason-file", "-"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "set-result-state")
	if !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"id": "res-1"}) {
		t.Fatalf("path %v", x.Calls[0].In.Path)
	}
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"reason":"The run checked the wrong commit","state":"retracted"}`)
	want := "Retracted result res-1. user ann@example.com, acting through token ci\\a retracted it at 2027-01-02T12:00:00Z. The reason: The run checked the wrong commit\n\n" +
		"The result stays readable, and it proves nothing from now on. Record a new result where the check still needs one.\nRecipients: unknown.\n"
	if got := printed(x); got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
}

func TestRetractNeedsAReasonAndRefusesNUL(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"res-1"}, {"res-1", "--reason", " \t"}} {
		x := &cmdtest.Exec{}
		err := run(t, "result retract", x, args...)
		wantUsage(t, x, err, "retract needs reason, the words that say why the result is wrong.")
	}
	x := &cmdtest.Exec{}
	err := run(t, "result retract", x, "--reason", "why")
	wantUsage(t, x, err, "ID")
	x = &cmdtest.Exec{}
	err = run(t, "result retract", x, "res-1", "--reason", "wrong\x00commit")
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Problem.Code != "NUL_CHARACTER" || len(x.Calls) != 0 {
		t.Fatalf("Run() = %#v, steps %v; want exit 1 NUL_CHARACTER and no step", err, x.Names())
	}
}

func TestRetractDryRunPrintsTheInputAndSendsNothing(t *testing.T) {
	t.Parallel()
	x := &cmdtest.Exec{}
	if err := run(t, "result retract", x, "res-1", "--reason", "wrong commit", "--dry-run"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if got, want := printed(x), "{\n  \"retract\": \"res-1\",\n  \"reason\": \"wrong commit\"\n}\n"; got != want || len(x.Calls) != 0 || x.SessionReads != 0 {
		t.Fatalf("stdout %q, steps %v; want %q and nothing sent", got, x.Names(), want)
	}
}
