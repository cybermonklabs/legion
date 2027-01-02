package projectcmd

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCheckUpdateSendsTodaysEdits(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testCheck, "proposed", "43"}))
	err := runNode(t, x, checkUpdate, testCheck, "--issue", "DSP-1", "--revision", "41", "--serves", testOtherRequirement, "--text", "Count the rows after the merge.",
		"--under", testOtherRequirement, "--when", "after_merge")
	if err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"fields":{"when":"after_merge"},"node":"`+testCheck+`","op":"set","revision":"41","serves":["`+testOtherRequirement+`"]},`+
		`{"node":"`+testCheck+`","op":"move","under":"`+testOtherRequirement+`"},`+
		`{"node":"`+testCheck+`","op":"text","text":"Count the rows after the merge."}]`)
	requireNodeText(t, x, testCheck, testProposed, "Revision: 43")
}

func TestCheckUpdateMovesUnderARequirementWithNoServes(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testCheck, "proposed", "42"}))
	if err := runNode(t, x, checkUpdate, testCheck, "--issue", "DSP-1", "--under", testOtherRequirement); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"node":"`+testCheck+`","op":"move","under":"`+testOtherRequirement+`"}]`)
}

func TestCheckUpdateRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{name: "a requirement as NODE", args: []string{testRequirement, "--text", "Count the rows."},
			want: `NODE must be a dispatch://check/<uuid>, got "` + testRequirement + `"`},
		{name: "no edit", args: []string{testCheck, "--revision", "41"},
			want: "NODE needs an edit (--text, --under, --informed-by or a field) or dispatch check delete NODE"},
		{name: "under a requirement it does not serve", args: []string{testCheck, "--serves", testRequirement, "--under", testOtherRequirement},
			want: "--serves must name " + testOtherRequirement + ", the requirement --under names"},
		{name: "a requirement served twice", args: []string{testCheck, "--serves", testRequirement, "--serves", "dispatch://requirement/01234567-0000-4000-8000-00000000000A", "--serves", "dispatch://requirement/01234567-0000-4000-8000-00000000000a"},
			want: "--serves names a requirement twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := nodeExec()
			requireNodeRefusal(t, x, runNode(t, x, checkUpdate, append(tc.args, "--issue", "DSP-1")...), tc.want)
		})
	}
}

func TestCheckUpdateDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	if err := runNode(t, x, checkUpdate, testCheck, "--issue", "DSP-1", "--when", "after_merge", "--revision", "41"); err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "when": "after_merge",
  "node": "`+testCheck+`",
  "revision": "41"
}`)
}

func TestCheckUpdateNextStepOfARefusal(t *testing.T) {
	x := nodeExec(dispatchRefusal("NODE_CHANGED", 409))
	x.Replies["resolve-issue"] = []cmdtest.Reply{cmdtest.JSON(map[string]any{"items": []map[string]string{{"key": "DSP-1"}}, "total": 1})}
	requireNodeHint(t, x, runNode(t, x, checkUpdate, testCheck, "--issue", "acme/api#4", "--text", "Count the rows."),
		"NODE_CHANGED", "The node changed: read it again with `dispatch read acme/api#4 --view conversation` and name its revision")
}
