package projectcmd

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func priorityFixtureWith(t *testing.T, name string, set map[string]any) []byte {
	t.Helper()
	var page map[string]any
	if err := json.Unmarshal(readsFixture(t, name), &page); err != nil {
		t.Fatal(err)
	}
	for key, value := range set {
		page[key] = value
	}
	body, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestPriorityListReadsOneBoundedPageByDefault(t *testing.T) {
	first := readsFixture(t, "priority_page1.json")
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-priority":    {{Body: first}, {Body: readsFixture(t, "priority_page2.json")}},
		"list-agent-state": {{Body: readsFixture(t, "agent_states.json")}},
	}}
	if err := readsRun(t, x, priorityList, "priority", "--project", "INFRA"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "list-priority", "list-agent-state")
	want := url.Values{"project": {"INFRA"}, "include": {"fault_issues"}, "limit": {"50"}}
	if !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	printed := readsRequireText(t, x, readsTSText(t, "priority_first_page")+"\nNext page: offset 1.\n")
	if printed.Kind != clikit.List || string(printed.Body) != string(first) {
		t.Errorf("printed kind %q body %s, want Dispatch's page byte for byte", printed.Kind, printed.Body)
	}
}

func TestPriorityListNamesTheNextPageFromThePageRead(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-priority": {
		{Body: priorityFixtureWith(t, "priority_quiet.json", map[string]any{"total": 4, "limit": 1, "offset": 2})},
	}}}
	if err := readsRun(t, x, priorityList, "priority", "--limit", "1", "--offset", "2"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "list-priority")
	want := url.Values{"include": {"fault_issues"}, "limit": {"1"}, "offset": {"2"}}
	if !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	readsRequireText(t, x, readsTSText(t, "priority_quiet")+"\nNext page: offset 3.\n")
}

func TestPriorityListRefusesABadPageBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"limit zero", []string{"--limit", "0"}, "--limit"},
		{"limit past the server's", []string{"--limit", "201"}, "--limit"},
		{"negative offset", []string{"--offset", "-1"}, "--offset"},
		{"all with a limit", []string{"--all", "--limit", "10"}, "--all"},
		{"all with an offset", []string{"--all", "--offset", "2"}, "--all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-priority": {{Body: readsFixture(t, "priority_quiet.json")}}}}
			readsRequireUsageWithoutCall(t, x, readsRun(t, x, priorityList, "priority", tc.args...), tc.want)
		})
	}
}

func TestPriorityListAllReadsEveryPageAndPrintsTheTSText(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-priority":    {{Body: readsFixture(t, "priority_page1.json")}, {Body: readsFixture(t, "priority_page2.json")}},
		"list-agent-state": {{Body: readsFixture(t, "agent_states.json")}},
	}}
	if err := readsRun(t, x, priorityList, "priority", "--project", "INFRA", "--all"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "list-priority", "list-priority", "list-agent-state")
	first := url.Values{"project": {"INFRA"}, "include": {"fault_issues"}, "limit": {"200"}}
	if !reflect.DeepEqual(x.Calls[0].In.Query, first) {
		t.Errorf("first page query = %v, want %v", x.Calls[0].In.Query, first)
	}
	second := url.Values{"project": {"INFRA"}, "include": {"fault_issues"}, "limit": {"200"}, "offset": {"1"}}
	if !reflect.DeepEqual(x.Calls[1].In.Query, second) {
		t.Errorf("second page query = %v, want %v", x.Calls[1].In.Query, second)
	}
	if ids := x.Calls[2].In.Query["id"]; !reflect.DeepEqual(ids, []string{readsSession}) {
		t.Errorf("agent state ids = %q, want the one claiming session", ids)
	}
	printed := readsRequireText(t, x, readsTSText(t, "priority")+"\n")
	if printed.Kind != clikit.List {
		t.Errorf("kind = %q, want list", printed.Kind)
	}
	var body struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total               int `json:"total"`
		WorkUnderNoPriority struct {
			Count int `json:"count"`
		} `json:"work_under_no_priority"`
	}
	if err := json.Unmarshal(printed.Body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 2 || body.Items[0].ID != "PRI-1" || body.Items[1].ID != "PRI-2" || body.Total != 2 || body.WorkUnderNoPriority.Count != 3 {
		t.Errorf("body = %s, want both pages' items in the first page's envelope", printed.Body)
	}
}

func TestPriorityListReadsNoAgentsWithoutASessionClaim(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-priority": {{Body: readsFixture(t, "priority_quiet.json")}}}}
	if err := readsRun(t, x, priorityList, "priority"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "list-priority")
	want := url.Values{"include": {"fault_issues"}, "limit": {"50"}}
	if !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	readsRequireText(t, x, readsTSText(t, "priority_quiet")+"\n")
}

func TestPriorityListEmptyPrintsTheServerWordsAndBody(t *testing.T) {
	body := readsFixture(t, "priority_empty.json")
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-priority": {{Body: body}}}}
	if err := readsRun(t, x, priorityList, "priority"); err != nil {
		t.Fatal(err)
	}
	printed := readsRequireText(t, x, readsTSText(t, "priority_empty")+"\n")
	if string(printed.Body) != string(body) {
		t.Errorf("body = %s, want the server's answer byte for byte", printed.Body)
	}
}

func TestPriorityListAgentReadFailureCallsLivenessUnknown(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-priority":    {{Body: readsFixture(t, "priority_page1.json")}, {Body: readsFixture(t, "priority_page2.json")}},
		"list-agent-state": {{Err: errors.New("listener down")}},
	}}
	if err := readsRun(t, x, priorityList, "priority", "--all"); err != nil {
		t.Fatal(err)
	}
	readsRequireText(t, x, readsTSText(t, "priority_agents_failed")+"\n")
}

func TestPriorityListRefusalFailsWithTheServerProblem(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-priority": {readsRefused(403, "FORBIDDEN", "no")}}}
	err := readsRun(t, x, priorityList, "priority")
	if err == nil || len(x.Printed) != 0 {
		t.Fatalf("err = %v, printed %+v; want the refusal and no output", err, x.Printed)
	}
}

func TestPriorityListDryRunPrintsTheParsedInput(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, priorityList, "priority", "--project", "INFRA", "--project", "DSP"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"project\": [\n    \"INFRA\",\n    \"DSP\"\n  ]\n}\n")
}

func TestPriorityListDryRunNamesTheGivenPage(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, priorityList, "priority", "--limit", "10", "--offset", "20"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"limit\": 10,\n  \"offset\": 20\n}\n")
}
