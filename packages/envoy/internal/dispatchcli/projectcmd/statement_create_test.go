package projectcmd

import (
	"testing"
)

func TestStatementCreateSendsTodaysCreate(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testRequirement, "proposed", "41"}))
	if err := runNode(t, x, statementCreate, "--issue", "DSP-1", "--text", "A reload keeps every saved row.", "--under", testAsk); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"kind":"requirement","op":"create","text":"A reload keeps every saved row.","under":"`+testAsk+`"}]`)
	requireNodeText(t, x, testRequirement, testProposed, "Revision: 41")
}

func TestStatementCreateCanonicalAddressesAndInformedBy(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testRequirement, "proposed", "41"}))
	err := runNode(t, x, statementCreate, "--issue", "DSP-1", "--under", " dispatch://DSP-1/comment/01234567-0000-4000-8000-0000000000AB ",
		"--informed-by", "dispatch://constraint/01234567-0000-4000-8000-0000000000CD", "--informed-by", testAsk, "--text", "Keep <each> row & more.")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"informed_by":["dispatch://constraint/01234567-0000-4000-8000-0000000000cd","`+testAsk+`"],"kind":"requirement","op":"create","text":"Keep <each> row & more.","under":"dispatch://DSP-1/comment/01234567-0000-4000-8000-0000000000ab"}]`)
}

func TestStatementCreateProposesTheFirstCheckInTheSameWrite(t *testing.T) {
	x := nodeExec(nodesAnswer(
		[3]string{testRequirement, "proposed", "41"},
		[3]string{testNewCheck, "proposed", "42"},
		[3]string{testRequirement, "proposed", "43"},
	))
	x.Files["control.txt"] = []byte("Drop the last row on save: the count must fail.")
	err := runNode(t, x, statementCreate, "--issue", "DSP-1", "--under", testAsk, "--text", "A reload keeps every saved row.",
		"--check-text", "Reload the page and count the rows.", "--check-negative-control-file", "control.txt", "--check-surface", "browser", "--check-removes")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"kind":"requirement","op":"create","text":"A reload keeps every saved row.","under":"`+testAsk+`"},`+
		`{"fields":{"negative_control":"Drop the last row on save: the count must fail.","removes":"true","surface":"browser"},"kind":"check","op":"create","serves":["op:1"],"text":"Reload the page and count the rows."}]`)
	requireNodeText(t, x, testRequirement, testProposed, "Revision: 43", testNewCheck, testProposed, "Revision: 42")
}

func TestStatementCreateReadsTextFromStdin(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testRequirement, "proposed", "41"}))
	x.Files["-"] = []byte("A reload keeps every saved row.\n")
	if err := runNode(t, x, statementCreate, "--issue", "DSP-1", "--under", testAsk, "--text-file", "-"); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"kind":"requirement","op":"create","text":"A reload keeps every saved row.\n","under":"`+testAsk+`"}]`)
}

func TestStatementCreateRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{name: "no source", args: []string{"--text", "Keep each row."},
			want: "--under is required to create: name the source the requirement stands under"},
		{name: "a source that is no exchange of the issue", args: []string{"--text", "Keep each row.", "--under", "dispatch://DSP-1/spec#b-r1"},
			want: `--under must be one of ` + testRequirementKinds + `, got "dispatch://DSP-1/spec#b-r1"`},
		{name: "a requirement as source", args: []string{"--text", "Keep each row.", "--under", testRequirement},
			want: `--under must be one of ` + testRequirementKinds + `, got "` + testRequirement + `"`},
		{name: "no text", args: []string{"--under", testAsk}, want: "--text is required to create"},
		{name: "empty text", args: []string{"--under", testAsk, "--text", ""}, want: "--text"},
		{name: "informed by a check", args: []string{"--under", testAsk, "--text", "Keep each row.", "--informed-by", testCheck},
			want: `--informed-by must be one of ` + testRequirementKinds + `, got "` + testCheck + `"`},
		{name: "a source of another issue", args: []string{"--under", "dispatch://DSP-2/ask/01234567-0000-4000-8000-000000000001", "--text", "Keep each row."},
			want: "issue DSP-1 and under dispatch://DSP-2/ask/01234567-0000-4000-8000-000000000001 name two issues"},
		{name: "a first check with no text", args: []string{"--under", testAsk, "--text", "Keep each row.", "--check-when", "after_merge"},
			want: "--check-text is required to create"},
		{name: "a before_merge first check with no negative control", args: []string{"--under", testAsk, "--text", "Keep each row.", "--check-text", "Count the rows."},
			want: "--check-negative-control is required for a before_merge check: name the change that must make the check fail"},
		{name: "a first check value the flag does not take", args: []string{"--under", testAsk, "--text", "Keep each row.", "--check-text", "Count the rows.", "--check-negative-control", "Drop one.", "--check-when", "later"},
			want: "--check-when"},
		{name: "a stdin path as text", args: []string{"--under", testAsk, "--text", "/dev/stdin"}, want: "--text-file -"},
		{name: "two flags that read stdin", args: []string{"--under", testAsk, "--text-file", "-", "--check-text-file", "/dev/stdin"},
			want: "--text-file - and --check-text-file /dev/stdin both read stdin; only one flag can"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			x.Files["-"] = []byte("x")
			x.Files["/dev/stdin"] = []byte("x")
			requireNodeRefusal(t, x, runNode(t, x, statementCreate, append([]string{"--issue", "DSP-1"}, tc.args...)...), tc.want)
		})
	}
}

func TestStatementCreateDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	if err := runNode(t, x, statementCreate, "--issue", "DSP-1", "--under", testAsk, "--text", "A reload keeps every saved row.", "--check-text", "Count the rows.", "--check-when", "after_merge"); err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "under": "`+testAsk+`",
  "text": "A reload keeps every saved row.",
  "check_text": "Count the rows.",
  "check_when": "after_merge"
}`)
}

func TestStatementCreateNextStepOfARefusal(t *testing.T) {
	for _, tc := range []struct {
		code, hint string
		args       []string
	}{
		{code: "NODE_NEEDS_SOURCE", hint: "Ask the person with dispatch ask create, and write the node --under their answer once they reply"},
		{code: "INFORMED_BY_UNREADABLE", hint: "Drop that --informed-by, or name an ask, comment, message or constraint of this issue that dispatch read REF shows you"},
		{code: "ISSUE_CLOSED", hint: "The issue is done or canceled and takes no requirement or check: write them on an open issue"},
		{code: "NEGATIVE_CONTROL_REQUIRED", args: []string{"--check-text", "Count the rows.", "--check-when", "after_merge"},
			hint: "Give --check-negative-control: the change to the code or data that must make the check fail"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := nodeExec(dispatchRefusal(tc.code, 400))
			err := runNode(t, x, statementCreate, append([]string{"--issue", "DSP-1", "--under", testAsk, "--text", "Keep each row."}, tc.args...)...)
			requireNodeHint(t, x, err, tc.code, tc.hint)
		})
	}
}
