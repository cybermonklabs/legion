package migrationcmd

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

type refusalCase struct {
	args  []string
	issue string
	want  string
}

// docReadCases are the calls of today's dispatch doc-read and the new form that each refusal
// names: spec check c-command-rows part (5) for an issue, no target with and without LEGION_ISSUE,
// a bare key and an artifact, and appendix A rows 248 to 263 of the parent design for --ref,
// --project with --artifact, --version and the -file twins of the target flags.
var docReadCases = []refusalCase{
	{args: []string{"--issue", "DSP-1"}, want: "dispatch read DSP-1/spec"},
	{args: nil, issue: "DSP-1", want: "dispatch read DSP-1/spec"},
	{args: []string{"DSP-1"}, want: "dispatch read DSP-1/spec"},
	{args: []string{"--issue", "DSP-1", "--artifact", "plan-md"}, want: "dispatch read DSP-1/artifact/plan-md"},
	{args: []string{"--issue=DSP-1", "--artifact=plan-md"}, want: "dispatch read DSP-1/artifact/plan-md"},
	{args: nil, want: "dispatch read KEY/spec"},
	{args: []string{"--project", "DSP", "--artifact", "notes-md"}, want: "dispatch read DSP/artifact/notes-md"},
	{args: []string{"--ref", "dispatch://DSP-1/artifact/plan-md"}, want: "dispatch read dispatch://DSP-1/artifact/plan-md"},
	{args: []string{"dispatch://DSP-1/artifact/plan-md"}, want: "dispatch read dispatch://DSP-1/artifact/plan-md"},
	{args: []string{"--ref", "DSP-1"}, want: "dispatch read DSP-1/spec"},
	{args: []string{"--issue", "DSP-1", "--version", "2"}, want: "dispatch read DSP-1/spec@v2"},
	{args: []string{"--issue", "DSP-1", "--artifact", "plan-md", "--version", "3"}, want: "dispatch read DSP-1/artifact/plan-md@v3"},
	{args: []string{"--issue-file", "key.txt"}, want: "dispatch read KEY/spec"},
	{args: []string{"--issue", "DSP-1", "--artifact-file", "slug.txt"}, want: "dispatch read DSP-1/artifact/SLUG"},
	{args: []string{"--issue", "DSP-1", "--as-of-file", "time.txt"}, want: "dispatch read DSP-1/spec"},
	{args: []string{"--issue", "DSP-1", "--blocks"}, want: "dispatch read DSP-1/spec"},
}

// handoffReadCases are the calls of today's dispatch handoff-read and the new form that each
// refusal names: spec check c-command-rows part (6) for a version, and appendix A rows 502 to 506
// of the parent design for the issue, the phase, their -file twins and --version as @vN.
var handoffReadCases = []refusalCase{
	{args: []string{"--issue", "DSP-1", "--phase", "build", "--version", "2"}, want: "dispatch read DSP-1/handoff/build@v2"},
	{args: []string{"--issue", "DSP-1", "--phase", "build"}, want: "dispatch read DSP-1/handoff/build"},
	{args: []string{"DSP-1", "--phase", "build"}, want: "dispatch read DSP-1/handoff/build"},
	{args: []string{"--phase", "build"}, issue: "DSP-1", want: "dispatch read DSP-1/handoff/build"},
	{args: []string{"--phase", "build"}, want: "dispatch read KEY/handoff/build"},
	{args: []string{"--issue", "DSP-1", "--phase-file", "phase.txt"}, want: "dispatch read DSP-1/handoff/PHASE"},
	{args: []string{"--issue-file", "key.txt", "--phase", "build"}, want: "dispatch read KEY/handoff/build"},
}

func refuse(t *testing.T, run dispatchcli.Run, c refusalCase) *clikit.CommandError {
	t.Helper()
	x := &cmdtest.Exec{Env: map[string]string{}}
	if c.issue != "" {
		x.Env["LEGION_ISSUE"] = c.issue
	}
	err := run(t.Context(), x, c.args)
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
		t.Fatalf("%v: got %v, want a usage refusal with exit 2", c.args, err)
	}
	if len(x.Calls) != 0 || len(x.RawCalls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("%v: steps %v, raw %d, printed %d; want none", c.args, x.Names(), len(x.RawCalls), len(x.Printed))
	}
	return refusal
}

// TestDocReadRefusal: dispatch doc-read exits 2 before any request and names the one dispatch read
// form of the document that the call asked for, never a bare read of the issue.
func TestDocReadRefusal(t *testing.T) {
	for _, c := range docReadCases {
		refusal := refuse(t, runDocRead, c)
		want := "dispatch doc-read is retired. Use " + c.want + "."
		if !slices.Equal(refusal.Problem.Problems, []string{want}) {
			t.Errorf("%v:\n got %q\nwant %q", c.args, refusal.Problem.Problems, want)
		}
	}
}

// TestHandoffReadRefusal: dispatch handoff-read exits 2 before any request and names the handoff
// of the phase it asked for, with @vN for a version.
func TestHandoffReadRefusal(t *testing.T) {
	for _, c := range handoffReadCases {
		refusal := refuse(t, runHandoffRead, c)
		want := "dispatch handoff-read is retired. Use " + c.want + "."
		if !slices.Equal(refusal.Problem.Problems, []string{want}) {
			t.Errorf("%v:\n got %q\nwant %q", c.args, refusal.Problem.Problems, want)
		}
	}
}
