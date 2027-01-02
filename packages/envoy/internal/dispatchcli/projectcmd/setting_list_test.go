package projectcmd

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestSettingListWithoutProjectNamesEverySettingAndReadsOnlyNewIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-new-issue": {cmdtest.JSON(map[string]string{"label": "", "session": ""})}}}
	if err := runSetting(t, x, settingList, "list"); err != nil {
		t.Fatal(err)
	}
	const want = `[{"setting":"legion-daemon","scope":"project"},{"setting":"default-repository","scope":"project"},` +
		`{"setting":"default-assignee","scope":"project"},{"setting":"gated-steps","scope":"project"},` +
		`{"setting":"proven-sessions","scope":"project"},{"setting":"architecture-sources","scope":"project"},` +
		`{"setting":"spec-sources","scope":"project"},{"setting":"new-issue","scope":"deployment","value":{"label":"","session":""}}]`
	if names := x.Names(); !reflect.DeepEqual(names, []string{"read-new-issue"}) {
		t.Fatalf("steps = %v, want only read-new-issue", names)
	}
	if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.List {
		t.Fatalf("printed = %+v, want one list", x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, want)
	requireIndentedText(t, x.Printed[0].Text, want)
	if len(x.Warnings) != 1 || !strings.Contains(x.Warnings[0], "--project KEY") {
		t.Errorf("warnings = %q, want one that names --project KEY", x.Warnings)
	}
}

func TestSettingListWithProjectGivesARowForEachValueAndRefusal(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-legion-daemon":            {cmdtest.JSON(map[string]string{"project": "CORE", "state_url": "https://daemon.internal.example"})},
		"list-project":                  {settingPage(map[string]any{"key": "CORE", "gated_steps": []string{}, "proven_sessions": false})},
		"list-project-default-assignee": {settingRefusal("OAUTH_SCOPE_REQUIRED", "person scope required", 403)},
		"list-architecture-source":      {settingPage()},
		"list-spec-source":              {cmdtest.JSON([]any{})},
		"read-new-issue":                {cmdtest.JSON(map[string]string{"label": "", "session": ""})},
	}}
	if err := runSetting(t, x, settingList, "list", "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.List {
		t.Fatalf("printed = %+v, want one list", x.Printed)
	}
	var rows []map[string]any
	if err := json.Unmarshal(x.Printed[0].Body, &rows); err != nil || len(rows) != 8 {
		t.Fatalf("body %s holds %d rows (%v), want 8", x.Printed[0].Body, len(rows), err)
	}
	refusal, _ := rows[2]["error"].(string)
	if _, hasValue := rows[2]["value"]; !strings.Contains(refusal, "OAUTH_SCOPE_REQUIRED") || hasValue {
		t.Errorf("default-assignee row = %v, want an error naming OAUTH_SCOPE_REQUIRED and no value", rows[2])
	}
	rows[2]["error"] = "refused"
	requireJSON(t, rows, `[{"setting":"legion-daemon","scope":"project","value":{"project":"CORE","state_url":"https://daemon.internal.example"}},`+
		`{"setting":"default-repository","scope":"project","value":null},{"setting":"default-assignee","scope":"project","error":"refused"},`+
		`{"setting":"gated-steps","scope":"project","value":[]},{"setting":"proven-sessions","scope":"project","value":false},`+
		`{"setting":"architecture-sources","scope":"project","value":[]},{"setting":"spec-sources","scope":"project","value":[]},`+
		`{"setting":"new-issue","scope":"deployment","value":{"label":"","session":""}}]`)
	if len(x.Warnings) != 0 {
		t.Errorf("warnings = %q, want none with --project", x.Warnings)
	}
	projects := 0
	for _, call := range x.Calls {
		switch call.Name {
		case "list-project":
			projects++
			if want := (url.Values{"limit": {"200"}, "offset": {"0"}}); !reflect.DeepEqual(call.In.Query, want) {
				t.Errorf("list-project query = %v, want %v", call.In.Query, want)
			}
		case "list-project-default-assignee":
			projects++
			if want := (url.Values{"include": {"default_assignee"}, "limit": {"200"}, "offset": {"0"}}); !reflect.DeepEqual(call.In.Query, want) {
				t.Errorf("default-assignee query = %v, want %v", call.In.Query, want)
			}
		case "read-legion-daemon", "list-architecture-source", "list-spec-source":
			if call.In.Path["key"] != "CORE" {
				t.Errorf("%s path = %v, want key CORE", call.Name, call.In.Path)
			}
		}
	}
	if projects != 2 {
		t.Errorf("steps = %v, want two reads of /api/v2/projects", x.Names())
	}
}

func TestSettingListFailsWhenNoSettingCanBeRead(t *testing.T) {
	unauthorized := settingRefusal("UNAUTHORIZED", "invalid token", 401)
	for _, args := range [][]string{{"list"}, {"list", "--project", "CORE"}} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{}}
		for _, step := range []string{"read-legion-daemon", "list-project", "list-project-default-assignee", "list-architecture-source", "list-spec-source", "read-new-issue"} {
			x.Replies[step] = []cmdtest.Reply{unauthorized, unauthorized}
		}
		err := runSetting(t, x, settingList, args...)
		if !strings.Contains(settingProblem(err), "UNAUTHORIZED") || len(x.Printed) != 0 {
			t.Errorf("%v: error %v and printed %+v, want a failure naming UNAUTHORIZED and nothing printed", args, err, x.Printed)
		}
	}
}

func TestSettingListRefusesAnInvalidProjectBeforeARequest(t *testing.T) {
	x := &cmdtest.Exec{}
	requireSettingUsage(t, x, runSetting(t, x, settingList, "list", "--project", "bad"), "project is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE")
}

func TestSettingListDryRunPrintsItsInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := runSetting(t, x, settingList, "list", "--project", "CORE", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 || x.SessionReads != 0 || len(x.Printed) != 1 {
		t.Fatalf("dry run sent %v, read the session %d times and printed %+v", x.Names(), x.SessionReads, x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, `{"action":"list","project":"CORE"}`)
}
