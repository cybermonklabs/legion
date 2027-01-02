package projectcmd

import (
	"testing"
)

func TestStatementUpdateSendsTodaysEdits(t *testing.T) {
	for _, tc := range []struct {
		name, ops string
		args      []string
	}{
		{name: "revision and text", args: []string{"--revision", "41", "--text", "Keep each row."},
			ops: `[{"node":"` + testRequirement + `","op":"text","revision":"41","text":"Keep each row."}]`},
		{name: "under", args: []string{"--under", testAsk},
			ops: `[{"node":"` + testRequirement + `","op":"move","under":"` + testAsk + `"}]`},
		{name: "informed by, under and text in that order", args: []string{"--under", testConstraint, "--informed-by", testAsk, "--text", "Keep each row.", "--revision", " 41 "},
			ops: `[{"informed_by":["` + testAsk + `"],"node":"` + testRequirement + `","op":"set","revision":"41"},` +
				`{"node":"` + testRequirement + `","op":"move","under":"` + testConstraint + `"},` +
				`{"node":"` + testRequirement + `","op":"text","text":"Keep each row."}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec(nodesAnswer([3]string{testRequirement, "proposed", "41"}))
			if err := runNode(t, x, statementUpdate, append([]string{testRequirement, "--issue", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			requireNodeBody(t, x, "DSP-1", tc.ops)
			requireNodeText(t, x, testRequirement, testProposed, "Revision: 41")
		})
	}
}

func TestStatementUpdateLowersTheNodeID(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{"dispatch://requirement/01234567-0000-4000-8000-0000000000ab", "accepted", "44"}))
	if err := runNode(t, x, statementUpdate, "dispatch://requirement/01234567-0000-4000-8000-0000000000AB", "--issue", "DSP-1", "--text", "Keep each row."); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"node":"dispatch://requirement/01234567-0000-4000-8000-0000000000ab","op":"text","text":"Keep each row."}]`)
	requireNodeText(t, x, "dispatch://requirement/01234567-0000-4000-8000-0000000000ab", "State: accepted.", "Revision: 44")
}

func TestStatementUpdateRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{name: "a check as NODE", args: []string{testCheck, "--text", "Keep each row."},
			want: `NODE must be a dispatch://requirement/<uuid>, got "` + testCheck + `"`},
		{name: "no edit", args: []string{testRequirement},
			want: "NODE needs an edit (--text, --under, --informed-by or a field) or dispatch statement delete NODE"},
		{name: "a revision alone", args: []string{testRequirement, "--revision", "41"},
			want: "NODE needs an edit (--text, --under, --informed-by or a field) or dispatch statement delete NODE"},
		{name: "informed by with no revision", args: []string{testRequirement, "--informed-by", testAsk},
			want: "--informed-by replaces the whole list, so it needs --revision: `dispatch read DSP-1 --view conversation` prints the node's revision beside its present list"},
		{name: "informed by with a blank revision", args: []string{testRequirement, "--informed-by", testAsk, "--revision", " "}, want: "--revision"},
		{name: "a check as source", args: []string{testRequirement, "--under", testCheck},
			want: `--under must be one of ` + testRequirementKinds + `, got "` + testCheck + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			requireNodeRefusal(t, x, runNode(t, x, statementUpdate, append(tc.args, "--issue", "DSP-1")...), tc.want)
		})
	}
}

func TestStatementUpdateDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	if err := runNode(t, x, statementUpdate, testRequirement, "--issue", "DSP-1", "--informed-by", testAsk, "--text", "Keep each row.", "--revision", "41"); err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "informed_by": [
    "`+testAsk+`"
  ],
  "text": "Keep each row.",
  "node": "`+testRequirement+`",
  "revision": "41"
}`)
}

func TestStatementUpdateNextStepOfARefusal(t *testing.T) {
	for _, tc := range []struct{ code, hint string }{
		{code: "NODE_CHANGED", hint: "The node changed: read it again with `dispatch read DSP-1 --view conversation` and name its revision"},
		{code: "NODE_GONE", hint: "The node is deleted: write a new one"},
		{code: "NODE_NEEDS_SOURCE", hint: "Ask the person with dispatch ask create, and write the node --under their answer once they reply"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := nodeExec(dispatchRefusal(tc.code, 409))
			requireNodeHint(t, x, runNode(t, x, statementUpdate, testRequirement, "--issue", "DSP-1", "--text", "Keep each row."), tc.code, tc.hint)
		})
	}
}
