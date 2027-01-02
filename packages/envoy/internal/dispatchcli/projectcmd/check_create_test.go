package projectcmd

import (
	"testing"
)

func TestCheckCreateSendsTodaysCreate(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testNewCheck, "proposed", "41"}))
	err := runNode(t, x, checkCreate, "--issue", "DSP-1", "--serves", testRequirement, "--text", "Reload the page and count the rows.",
		"--negative-control", "Drop the last row on save: the count must fail.")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"fields":{"negative_control":"Drop the last row on save: the count must fail."},"kind":"check","op":"create","serves":["`+testRequirement+`"],"text":"Reload the page and count the rows."}]`)
	requireNodeText(t, x, testNewCheck, testProposed, "Revision: 41")
}

func TestCheckCreateSendsEveryFieldAsText(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testNewCheck, "proposed", "41"}))
	x.Files["-"] = []byte("Stop saving the last row.")
	err := runNode(t, x, checkCreate, "--issue", "DSP-1", "--serves", testRequirement, "--serves", testOtherRequirement, "--under", testOtherRequirement,
		"--text", "Count the rows.", "--negative-control-file", "-", "--when", "after_merge", "--surface", "api", "--run", "go test ./...",
		"--ci-check", "build", "--ci-repo", "acme/api", "--branches", "main", "--subject", "graph", "--procedure", "program", "--program", "dispatch",
		"--runner", "go", "--selector", "TestRows", "--job", "ci", "--time-limit", "720h", "--statement", "s1", "--base", "v3", "--removes=false")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"fields":{"base":"v3","branches":"main","ci_check":"build","ci_repo":"acme/api","job":"ci","negative_control":"Stop saving the last row.",`+
		`"procedure":"program","program":"dispatch","removes":"false","run":"go test ./...","runner":"go","selector":"TestRows","statement":"s1","subject":"graph",`+
		`"surface":"api","time_limit":"720h","when":"after_merge"},"kind":"check","op":"create","serves":["`+testRequirement+`","`+testOtherRequirement+`"],"text":"Count the rows.","under":"`+testOtherRequirement+`"}]`)
}

func TestCheckCreateAfterMergeNeedsNoNegativeControl(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testNewCheck, "proposed", "41"}))
	if err := runNode(t, x, checkCreate, "--issue", "DSP-1", "--serves", testRequirement, "--under", testAsk, "--text", "Count the rows.", "--when", "default_branch"); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"fields":{"when":"default_branch"},"kind":"check","op":"create","serves":["`+testRequirement+`"],"text":"Count the rows.","under":"`+testAsk+`"}]`)
}

func TestCheckCreateRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{name: "a requirement served twice", args: []string{"--serves", testRequirement, "--serves", testRequirement, "--text", "Count the rows.", "--negative-control", "Drop one."},
			want: "--serves names a requirement twice"},
		{name: "before_merge with no negative control", args: []string{"--serves", testRequirement, "--text", "Count the rows."},
			want: "--negative-control is required for a before_merge check: name the change that must make the check fail"},
		{name: "no served requirement", args: []string{"--under", testAsk, "--text", "Count the rows.", "--negative-control", "Drop one."},
			want: "--serves is required to create: name each requirement the check proves"},
		{name: "a served address that is no requirement", args: []string{"--serves", testCheck, "--text", "Count the rows.", "--negative-control", "Drop one."},
			want: `--serves must be a dispatch://requirement/<uuid>, got "` + testCheck + `"`},
		{name: "under a requirement it does not serve", args: []string{"--serves", testRequirement, "--under", testOtherRequirement, "--text", "Count the rows.", "--negative-control", "Drop one."},
			want: "--serves must name " + testOtherRequirement + ", the requirement --under names"},
		{name: "no text", args: []string{"--serves", testRequirement, "--negative-control", "Drop one."}, want: "--text is required to create"},
		{name: "a value --when does not take", args: []string{"--serves", testRequirement, "--text", "Count the rows.", "--negative-control", "Drop one.", "--when", "later"}, want: "--when"},
		{name: "a stdin path as negative control", args: []string{"--serves", testRequirement, "--text", "Count the rows.", "--negative-control", "/dev/fd/0"}, want: "--negative-control-file -"},
		{name: "two flags that read stdin", args: []string{"--serves", testRequirement, "--negative-control-file", "/proc/self/fd/0", "--text-file", "-"},
			want: "--negative-control-file /proc/self/fd/0 and --text-file - both read stdin; only one flag can"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			x.Files["-"] = []byte("x")
			x.Files["/proc/self/fd/0"] = []byte("x")
			requireNodeRefusal(t, x, runNode(t, x, checkCreate, append([]string{"--issue", "DSP-1"}, tc.args...)...), tc.want)
		})
	}
}

func TestCheckCreateDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	err := runNode(t, x, checkCreate, "--issue", "DSP-1", "--serves", testRequirement, "--text", "Reload the page and count the rows.",
		"--negative-control", "Drop the last row on save: the count must fail.", "--removes")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "serves": [
    "`+testRequirement+`"
  ],
  "text": "Reload the page and count the rows.",
  "negative_control": "Drop the last row on save: the count must fail.",
  "removes": true
}`)
}

func TestCheckCreateNextStepOfARefusal(t *testing.T) {
	for _, tc := range []struct{ code, hint string }{
		{code: "NEGATIVE_CONTROL_REQUIRED", hint: "Give --negative-control: the change to the code or data that must make the check fail"},
		{code: "NODE_NEEDS_SOURCE", hint: "Ask the person with dispatch ask create, and write the node --under their answer once they reply"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := nodeExec(dispatchRefusal(tc.code, 400))
			err := runNode(t, x, checkCreate, "--issue", "DSP-1", "--serves", testRequirement, "--text", "Count the rows.", "--when", "after_merge")
			requireNodeHint(t, x, err, tc.code, tc.hint)
		})
	}
}
