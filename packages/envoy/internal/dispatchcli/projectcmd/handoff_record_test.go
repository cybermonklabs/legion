package projectcmd

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const readsHandoffBody = `{"head":"abc123","note":"Ready for review."}`

func readsHandoffExec(t *testing.T) *cmdtest.Exec {
	return &cmdtest.Exec{
		Identity: dispatchcli.Identity{Session: readsSession, Source: dispatchcli.Launcher},
		Place:    dispatchcli.Origin{SessionID: readsSession},
		Replies:  map[string][]cmdtest.Reply{"create-handoff": {{Status: 201, Body: readsFixture(t, "handoff.json")}}},
	}
}

func readsSentHandoff(t *testing.T, x *cmdtest.Exec, call int) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(x.Calls[call].In.Body)
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		t.Fatal(err)
	}
	return sent
}

func TestHandoffRecordSendsTheBodyTextAndPrintsTheTSLine(t *testing.T) {
	x := readsHandoffExec(t)
	if err := readsRun(t, x, handoffRecord, "handoff", "--issue", "DSP-1", "--phase", "implement", "--body", readsHandoffBody); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "create-handoff")
	if !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"key": "DSP-1"}) {
		t.Errorf("path = %v, want key DSP-1", x.Calls[0].In.Path)
	}
	sent := readsSentHandoff(t, x, 0)
	var actor struct{ Kind, ID string }
	var phase, body string
	if json.Unmarshal(sent["actor"], &actor) != nil || json.Unmarshal(sent["phase"], &phase) != nil || json.Unmarshal(sent["body"], &body) != nil {
		t.Fatalf("sent %v, want actor, phase and body strings", sent)
	}
	if len(sent) != 3 || actor.Kind != "session" || actor.ID != readsSession || phase != "implement" || body != readsHandoffBody {
		t.Errorf("sent %v, want the session actor, the phase and the body text kept whole", sent)
	}
	printed := readsRequireText(t, x, "Recorded the implement handoff of DSP-1, version 3 (id h-1)\n")
	if printed.Kind != clikit.Resource || string(printed.Body) != string(readsFixture(t, "handoff.json")) {
		t.Errorf("printed %q %s, want the answer as a resource", printed.Kind, printed.Body)
	}
}

func TestHandoffRecordReadsTheBodyFile(t *testing.T) {
	x := readsHandoffExec(t)
	x.Files = map[string][]byte{"handoff.json": []byte(readsHandoffBody + "\n")}
	if err := readsRun(t, x, handoffRecord, "handoff", "--issue", "DSP-1", "--phase", "implement", "--body-file", "handoff.json"); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := json.Unmarshal(readsSentHandoff(t, x, 0)["body"], &body); err != nil || body != readsHandoffBody+"\n" {
		t.Errorf("body = %q, want the file's text whole", body)
	}
}

func TestHandoffRecordResolvesAnExternalReferenceAndLegionIssue(t *testing.T) {
	x := readsHandoffExec(t)
	x.Replies["resolve-issue"] = []cmdtest.Reply{{Body: []byte(`{"items":[{"key":"DSP-1"}],"total":1,"limit":20,"offset":0}`)}}
	if err := readsRun(t, x, handoffRecord, "handoff", "--issue", "cybermonklabs/legion#7", "--phase", "review", "--body", "{}"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "resolve-issue", "create-handoff")
	if !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"ref": {"cybermonklabs/legion#7"}}) || x.Calls[1].In.Path["key"] != "DSP-1" {
		t.Errorf("calls = %+v, want ref alone and then the resolved key", x.Calls)
	}
	y := readsHandoffExec(t)
	y.Env = map[string]string{"LEGION_ISSUE": "DSP-9"}
	if err := readsRun(t, y, handoffRecord, "handoff", "--phase", "review", "--body", "{}"); err != nil {
		t.Fatal(err)
	}
	if y.Calls[0].In.Path["key"] != "DSP-9" {
		t.Errorf("path = %v, want LEGION_ISSUE's key", y.Calls[0].In.Path)
	}
}

func TestHandoffRecordRefusesBeforeAnyRequest(t *testing.T) {
	phaseRule := "phase is not a handoff phase: a lowercase letter, then up to 31 lowercase letters, digits or hyphens, such as implement"
	bodyRule := `body is not one JSON object: a handoff body is a JSON object such as {"head":"<the commit your phase ended at>","note":"<one paragraph for the next role>"}`
	for _, tc := range []struct {
		name string
		args []string
		say  string
	}{
		{"capital phase", []string{"--issue", "DSP-1", "--phase", "Implement", "--body", "{}"}, phaseRule},
		{"long phase", []string{"--issue", "DSP-1", "--phase", "a" + strings.Repeat("b", 32), "--body", "{}"}, phaseRule},
		{"array body", []string{"--issue", "DSP-1", "--phase", "implement", "--body", "[1]"}, bodyRule},
		{"scalar body", []string{"--issue", "DSP-1", "--phase", "implement", "--body", "3"}, bodyRule},
		{"broken body", []string{"--issue", "DSP-1", "--phase", "implement", "--body", "{"}, bodyRule},
		{"null body", []string{"--issue", "DSP-1", "--phase", "implement", "--body", "null"}, bodyRule},
		{"no issue", []string{"--phase", "implement", "--body", "{}"}, "--issue"},
		{"too long", []string{"--issue", "DSP-1", "--phase", "implement", "--body", `{"note":"` + strings.Repeat("x", 262144) + `"}`}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := readsHandoffExec(t)
			readsRequireUsageWithoutCall(t, x, readsRun(t, x, handoffRecord, "handoff", tc.args...), tc.say)
		})
	}
}

func TestHandoffRecordRefusesAStdinPathInline(t *testing.T) {
	x := readsHandoffExec(t)
	err := readsRun(t, x, handoffRecord, "handoff", "--issue", "DSP-1", "--phase", "implement", "--body", "/dev/stdin")
	if err == nil || !strings.Contains(err.Error()+readsProblemText(err), "--body-file -") || len(x.Calls) != 0 {
		t.Errorf("err = %v, calls %+v; want a refusal naming --body-file - and no request", err, x.Calls)
	}
}

func readsProblemText(err error) string {
	if failure, ok := err.(*clikit.CommandError); ok {
		return strings.Join(failure.Problem.Problems, " ")
	}
	return ""
}

func TestHandoffRecordWithoutASessionFails(t *testing.T) {
	x := readsHandoffExec(t)
	x.Identity = dispatchcli.Identity{Source: dispatchcli.NoSession}
	x.Place = dispatchcli.Origin{}
	readsRequireExit(t, x, readsRun(t, x, handoffRecord, "handoff", "--issue", "DSP-1", "--phase", "implement", "--body", "{}"), clikit.Failed, "NO_SESSION")
	readsRequireCalls(t, x)
}

func TestHandoffRecordDryRunSendsNothing(t *testing.T) {
	x := readsHandoffExec(t)
	x.Dry = true
	if err := readsRun(t, x, handoffRecord, "handoff", "--issue", "DSP-1", "--phase", "implement", "--body", `{"head":"abc"}`); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"issue\": \"DSP-1\",\n  \"phase\": \"implement\",\n  \"body\": \"{\\\"head\\\":\\\"abc\\\"}\"\n}\n")
}
