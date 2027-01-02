package projectcmd

import (
	"testing"
)

func TestStatementDeleteSendsTodaysDelete(t *testing.T) {
	for _, tc := range []struct {
		name, ops string
		args      []string
	}{
		{name: "delete", ops: `[{"node":"` + testRequirement + `","op":"delete"}]`},
		{name: "delete at a revision", args: []string{"--revision", "41"}, ops: `[{"node":"` + testRequirement + `","op":"delete","revision":"41"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec(nodesAnswer([3]string{testRequirement, "gone", "41"}))
			if err := runNode(t, x, statementDelete, append([]string{testRequirement, "--issue", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			requireNodeBody(t, x, "DSP-1", tc.ops)
			requireNodeText(t, x, testRequirement, "State: gone.", "Revision: 41")
		})
	}
}

func TestStatementDeleteRefusesAnotherNode(t *testing.T) {
	for _, node := range []string{testCheck, testAsk, "01234567-0000-4000-8000-000000000001"} {
		t.Run(node, func(t *testing.T) {
			x := nodeExec()
			requireNodeRefusal(t, x, runNode(t, x, statementDelete, node, "--issue", "DSP-1"), `NODE must be a dispatch://requirement/<uuid>, got "`+node+`"`)
		})
	}
}

func TestStatementDeleteDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	if err := runNode(t, x, statementDelete, testRequirement, "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "node": "`+testRequirement+`",
  "delete": true
}`)
}

func TestStatementDeleteNextStepOfARefusal(t *testing.T) {
	for _, tc := range []struct{ code, hint string }{
		{code: "DELETE_NOT_PERMITTED", hint: "A session deletes only a proposal it wrote that a person never accepted: ask a person to reject this one in the issue's Conversation tab"},
		{code: "REQUIREMENT_HAS_CHECKS", hint: "Delete the checks it names first, or give each another requirement with dispatch check update <check> --serves <other requirement>, adding --under <other requirement> when the check stands under this one"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := nodeExec(dispatchRefusal(tc.code, 409))
			requireNodeHint(t, x, runNode(t, x, statementDelete, testRequirement, "--issue", "DSP-1"), tc.code, tc.hint)
		})
	}
}
