package projectcmd

import (
	"encoding/json"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func stepFixtureItems(t *testing.T) json.RawMessage {
	t.Helper()
	var page struct {
		Items json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(readsFixture(t, "step_tasks.json"), &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func TestStepListReadsOneBoundedPage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		args         []string
		limit        int
		offset       int
		query        url.Values
		nextPageLine string
	}{
		{"by default", nil, 50, 0, url.Values{"limit": {"50"}, "offset": {"0"}}, "Next page: offset 2."},
		{"from a given page", []string{"--limit", "2", "--offset", "1"}, 2, 1, url.Values{"limit": {"2"}, "offset": {"1"}}, "Next page: offset 3."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := stepFixtureItems(t)
			answer, err := json.Marshal(map[string]any{"items": items, "total": 5, "limit": tc.limit, "offset": tc.offset})
			if err != nil {
				t.Fatal(err)
			}
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-step-task": {{Body: answer}, {Body: answer}}}}
			if err := readsRun(t, x, stepList, "step", append([]string{"--issue", "DSP-1"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			readsRequireCalls(t, x, "list-step-task")
			if !reflect.DeepEqual(x.Calls[0].In.Query, tc.query) {
				t.Errorf("query = %v, want %v", x.Calls[0].In.Query, tc.query)
			}
			printed := readsRequireText(t, x, readsTSText(t, "steps")+"\n"+tc.nextPageLine+"\n")
			want, _ := json.Marshal(map[string]any{"issue": "DSP-1", "items": items, "total": 5})
			readsJSONEqual(t, printed.Body, want)
		})
	}
}

func TestStepListAllPrintsTheTSTextAndEveryTask(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-step-task": {{Body: readsFixture(t, "step_tasks.json")}}}}
	if err := readsRun(t, x, stepList, "step", "--issue", "DSP-1", "--all"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "list-step-task")
	if !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"key": "DSP-1"}) {
		t.Errorf("path = %v, want key DSP-1", x.Calls[0].In.Path)
	}
	if !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"limit": {"200"}, "offset": {"0"}}) {
		t.Errorf("query = %v, want limit 200 and offset 0", x.Calls[0].In.Query)
	}
	printed := readsRequireText(t, x, readsTSText(t, "steps")+"\n")
	if printed.Kind != clikit.List {
		t.Errorf("kind = %q, want list", printed.Kind)
	}
	want, _ := json.Marshal(map[string]any{"issue": "DSP-1", "items": stepFixtureItems(t), "total": 2})
	readsJSONEqual(t, printed.Body, want)
}

func TestStepListNoTasks(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-step-task": {{Body: []byte(`{"items":[],"total":0}`)}}}}
	if err := readsRun(t, x, stepList, "step", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	readsRequireText(t, x, readsTSText(t, "steps_empty")+"\n")
}

func TestStepListResolvesAnExternalReferenceByRefAlone(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"resolve-issue":  {{Body: []byte(`{"items":[{"key":"DSP-1"}],"total":1,"limit":20,"offset":0}`)}},
		"list-step-task": {{Body: []byte(`{"items":[],"total":0}`)}},
	}}
	if err := readsRun(t, x, stepList, "step", "--issue", "cybermonklabs/legion#42"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "resolve-issue", "list-step-task")
	if !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"ref": {"cybermonklabs/legion#42"}}) {
		t.Errorf("resolve query = %v, want ref alone", x.Calls[0].In.Query)
	}
	if x.Calls[1].In.Path["key"] != "DSP-1" {
		t.Errorf("path = %v, want the resolved key", x.Calls[1].In.Path)
	}
}

func TestStepListExternalReferenceLinkedToNoneOrSeveral(t *testing.T) {
	for _, tc := range []struct{ name, items, code string }{
		{"none", `[]`, "ISSUE_NOT_FOUND"},
		{"several", `[{"key":"DSP-2"},{"key":"DSP-1"}]`, "AMBIGUOUS_ISSUE_REF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"resolve-issue": {{Body: []byte(`{"items":` + tc.items + `,"total":0,"limit":20,"offset":0}`)}}}}
			readsRequireExit(t, x, readsRun(t, x, stepList, "step", "--issue", "cybermonklabs/legion#42"), clikit.Failed, tc.code)
			readsRequireCalls(t, x, "resolve-issue")
		})
	}
}

func TestStepListIssueDefaultsToLegionIssue(t *testing.T) {
	x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-7"}, Replies: map[string][]cmdtest.Reply{"list-step-task": {{Body: []byte(`{"items":[],"total":0}`)}}}}
	if err := readsRun(t, x, stepList, "step"); err != nil {
		t.Fatal(err)
	}
	if x.Calls[0].In.Path["key"] != "DSP-7" {
		t.Errorf("path = %v, want LEGION_ISSUE's key", x.Calls[0].In.Path)
	}
}

func TestStepListRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no issue", nil, "--issue"},
		{"not an issue", []string{"--issue", "not a ref"}, "--issue"},
		{"limit zero", []string{"--issue", "DSP-1", "--limit", "0"}, "--limit"},
		{"limit past the server's", []string{"--issue", "DSP-1", "--limit", "201"}, "--limit"},
		{"negative offset", []string{"--issue", "DSP-1", "--offset", "-1"}, "--offset"},
		{"all with a limit", []string{"--issue", "DSP-1", "--all", "--limit", "10"}, "--all"},
		{"all with an offset", []string{"--issue", "DSP-1", "--all", "--offset", "2"}, "--all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{}
			readsRequireUsageWithoutCall(t, x, readsRun(t, x, stepList, "step", tc.args...), tc.want)
		})
	}
}

func TestStepListDryRunSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, stepList, "step", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"issue\": \"DSP-1\"\n}\n")
}

func TestStepListDryRunNamesTheGivenPage(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, stepList, "step", "--issue", "DSP-1", "--all"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"issue\": \"DSP-1\",\n  \"all\": true\n}\n")
}
