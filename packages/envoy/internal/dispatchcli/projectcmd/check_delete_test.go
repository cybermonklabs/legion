package projectcmd

import (
	"testing"
)

func TestCheckDeleteSendsTodaysDelete(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testCheck, "gone", "41"}))
	if err := runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"node":"`+testCheck+`","op":"delete"}]`)
	requireNodeText(t, x, testCheck, "State: gone.", "Revision: 41")
}

func TestCheckDeleteAtARevision(t *testing.T) {
	x := nodeExec(nodesAnswer([3]string{testCheck, "gone", "42"}))
	if err := runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1", "--revision", "41"); err != nil {
		t.Fatal(err)
	}
	requireNodeBody(t, x, "DSP-1", `[{"node":"`+testCheck+`","op":"delete","revision":"41"}]`)
}

func TestCheckDeleteRefusesAnotherNode(t *testing.T) {
	x := nodeExec()
	requireNodeRefusal(t, x, runNode(t, x, checkDelete, testRequirement, "--issue", "DSP-1"), `NODE must be a dispatch://check/<uuid>, got "`+testRequirement+`"`)
}

func TestCheckDeleteDryRunPrintsTheCallAndSendsNothing(t *testing.T) {
	x := nodeExec()
	x.Dry = true
	if err := runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1", "--revision", "41"); err != nil {
		t.Fatal(err)
	}
	requireNodeDryRun(t, x, `{
  "issue": "DSP-1",
  "node": "`+testCheck+`",
  "revision": "41",
  "delete": true
}`)
}

func TestCheckDeleteNextStepOfARefusal(t *testing.T) {
	x := nodeExec(dispatchRefusal("DELETE_NOT_PERMITTED", 403))
	requireNodeHint(t, x, runNode(t, x, checkDelete, testCheck, "--issue", "DSP-1"), "DELETE_NOT_PERMITTED",
		"A session deletes only a proposal it wrote that a person never accepted: ask a person to reject this one in the issue's Conversation tab")
}
