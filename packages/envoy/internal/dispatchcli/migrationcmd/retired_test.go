package migrationcmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	planActor   = `,"actor":{"kind":"session","id":"<session>"}`
	planValues  = "With your own values in it, this call does the job: "
	planGone    = "Only a person can move a lens, finding, risk or constraint to gone; its author can mark it overtaken instead."
	testSession = "0190a7c2-session"
)

type retiredCaller struct {
	name     string
	identity dispatchcli.Identity
	err      error
	problem  string
}

var retiredCallers = []retiredCaller{
	{name: "named session", identity: dispatchcli.Identity{Session: testSession, Source: dispatchcli.Terminal}},
	{name: "no session", identity: dispatchcli.Identity{Source: dispatchcli.NoSession}},
	{name: "blank session", identity: dispatchcli.Identity{Session: " \t", Source: dispatchcli.Terminal}},
	{name: "problem", err: &clikit.CommandError{Exit: clikit.BadUsage, Problem: clikit.Problem{Code: clikit.CodeUsage, Detail: "dispatch: this shell names no usable session"}}, problem: "this shell names no usable session."},
	{name: "problem with a period", err: &clikit.CommandError{Exit: clikit.Failed, Problem: clikit.Problem{Code: "UNKNOWN_HOST", Detail: "The host is unknown."}}, problem: "The host is unknown."},
	{name: "problem of another error", err: errors.New("dispatch: no credential"), problem: "no credential."},
}

func insertBefore(line, marker, text string) string {
	at := strings.Index(line, marker)
	if at < 0 {
		return line
	}
	return line[:at] + text + line[at:]
}

func expectedRetiredLine(name string, caller retiredCaller) (string, error) {
	line, ok := planNamedLines[name]
	if !ok {
		return "", fmt.Errorf("the plan gives no line for %s", name)
	}
	again := fmt.Sprintf("run `dispatch %s` again", name)
	switch {
	case caller.err != nil:
		line = strings.Replace(line, planActor, "", 1)
		return insertBefore(line, planValues, fmt.Sprintf("`dispatch api` is refused here too: %s Set that right first, and %s. ", caller.problem, again)), nil
	case strings.TrimSpace(caller.identity.Session) == "":
		if !strings.Contains(line, planActor) {
			return line, nil
		}
		line = strings.Replace(line, planActor, "", 1)
		return insertBefore(line, planValues, fmt.Sprintf("If you call with a token and not with your own sign-in, first set DISPATCH_SESSION_ID to the id of your session and %s: the call then names that session. ", again)), nil
	default:
		return strings.ReplaceAll(line, "<session>", caller.identity.Session), nil
	}
}

// TestPlanLinesForTheCallerCases: the derivation of the forms for no named session and for a
// caller with a problem reproduces the two lines of `lens` that plan task #dispatch-commands gives
// for those cases, and eight of the eleven plan lines are writes with an actor.
func TestPlanLinesForTheCallerCases(t *testing.T) {
	noSession, err := expectedRetiredLine("lens", retiredCallers[1])
	if err != nil || noSession != planLensNoSession {
		t.Fatalf("no-session form of lens:\n got %q (%v)\nwant %q", noSession, err, planLensNoSession)
	}
	problem, err := expectedRetiredLine("lens", retiredCaller{err: errors.New("x"), problem: "PROBLEM SENTENCE."})
	if err != nil || problem != planLensProblem {
		t.Fatalf("problem form of lens:\n got %q (%v)\nwant %q", problem, err, planLensProblem)
	}
	var writes []string
	for name, line := range planNamedLines {
		if strings.Contains(line, planActor) {
			writes = append(writes, name)
		}
	}
	slices.Sort(writes)
	want := []string{"constraint", "finding", "lens", "pointer", "premortem-convert", "risk", "settle", "state"}
	if !slices.Equal(writes, want) {
		t.Fatalf("writes of the plan lines %v, want %v", writes, want)
	}
}

func checkRetiredLines(table []retiredCommand) error {
	var names []string
	for _, command := range table {
		names = append(names, command.name)
	}
	var planned []string
	for name := range planNamedLines {
		planned = append(planned, name)
	}
	slices.Sort(names)
	slices.Sort(planned)
	if !slices.Equal(names, planned) {
		return fmt.Errorf("retired commands %v, the plan's eleven %v", names, planned)
	}
	var problems []string
	for _, command := range table {
		for _, caller := range retiredCallers {
			want, err := expectedRetiredLine(command.name, caller)
			if err != nil {
				return err
			}
			if got := retiredLine(command, caller.identity, caller.err); got != want {
				problems = append(problems, fmt.Sprintf("%s, %s:\n got %q\nwant %q", command.name, caller.name, got, want))
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// TestRetiredLines: each of the eleven INFRA-10520 commands gives the line that plan task
// #dispatch-commands copies from the TypeScript at a7678aaaa04f, for a named session, for no named
// session (a blank session counts as none), and for a caller whose session read has a problem.
func TestRetiredLines(t *testing.T) {
	if err := checkRetiredLines(retiredCommands); err != nil {
		t.Fatal(err)
	}
}

// TestRetiredLinesGoneSentence: the sentence on who can move a lens, finding, risk or constraint to
// gone stands in the line of state and in no other line, and a planted move of it fails the check
// and names the command (c-dispatch-tree negative controls v and x).
func TestRetiredLinesGoneSentence(t *testing.T) {
	for name, line := range planNamedLines {
		if strings.Contains(line, planGone) != (name == "state") {
			t.Fatalf("plan line of %s: gone sentence present %v", name, strings.Contains(line, planGone))
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*retiredCommand)
	}{
		{"settle", func(c *retiredCommand) { c.rule += " " + planGone }},
		{"state", func(c *retiredCommand) { c.rule = strings.TrimSuffix(strings.TrimSuffix(c.rule, planGone), " ") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := slices.Clone(retiredCommands)
			for i := range table {
				if table[i].name == tc.name {
					tc.change(&table[i])
				}
			}
			err := checkRetiredLines(table)
			if err == nil || !strings.Contains(err.Error(), tc.name+", ") {
				t.Fatalf("planted fault in %s: check gave %v", tc.name, err)
			}
		})
	}
}

// TestRetiredRun: the hidden leaf of each retired command reads the session once and exits 2 with
// its line, and sends no step and no raw request and prints no success.
func TestRetiredRun(t *testing.T) {
	for _, command := range retiredCommands {
		for _, caller := range retiredCallers {
			t.Run(command.name+"/"+caller.name, func(t *testing.T) {
				x := &cmdtest.Exec{Identity: caller.identity, SessionErr: caller.err}
				err := runRetired(command)(t.Context(), x, []string{"--issue", "DSP-1", "--help"})
				var refusal *clikit.CommandError
				if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
					t.Fatalf("got %v, want a usage refusal with exit 2", err)
				}
				want, _ := expectedRetiredLine(command.name, caller)
				if !slices.Equal(refusal.Problem.Problems, []string{want}) {
					t.Fatalf("problems %q, want the one line %q", refusal.Problem.Problems, want)
				}
				if len(x.Calls) != 0 || len(x.RawCalls) != 0 || len(x.Printed) != 0 || x.SessionReads != 1 {
					t.Fatalf("steps %v, raw %d, printed %d, session reads %d; want none, none, none and one", x.Names(), len(x.RawCalls), len(x.Printed), x.SessionReads)
				}
			})
		}
	}
}
