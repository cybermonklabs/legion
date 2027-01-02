package projectcmd

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestSettingViewReadsEachSettingFromItsStep(t *testing.T) {
	projects := settingPage(map[string]any{"key": "CORE", "gated_steps": []string{"review"}, "proven_sessions": false, "default_repository": "acme/widgets", "default_assignee": "alice"})
	for _, tc := range []struct {
		args  []string
		step  string
		reply cmdtest.Reply
		path  map[string]string
		query url.Values
		value string
	}{
		{[]string{"new-issue"}, "read-new-issue", cmdtest.JSON(map[string]string{"label": "", "session": ""}), nil, nil, `{"label":"","session":""}`},
		{[]string{"proven-sessions", "--project", "CORE"}, "list-project", projects, nil, url.Values{"limit": {"200"}, "offset": {"0"}}, `false`},
		{[]string{"gated-steps", "--project", "CORE"}, "list-project", projects, nil, url.Values{"limit": {"200"}, "offset": {"0"}}, `["review"]`},
		{[]string{"default-repository", "--project", "CORE"}, "list-project", projects, nil, url.Values{"limit": {"200"}, "offset": {"0"}}, `"acme/widgets"`},
		{[]string{"default-assignee", "--project", "CORE"}, "list-project-default-assignee", projects, nil, url.Values{"include": {"default_assignee"}, "limit": {"200"}, "offset": {"0"}}, `"alice"`},
		{[]string{"legion-daemon", "--project", "CORE"}, "read-legion-daemon", cmdtest.JSON(map[string]string{"project": "CORE", "state_url": "https://daemon.internal.example"}), map[string]string{"key": "CORE"}, nil, `{"project":"CORE","state_url":"https://daemon.internal.example"}`},
		{[]string{"legion-daemon", "--project", "CORE"}, "read-legion-daemon", cmdtest.Reply{Status: 200, Body: []byte("null")}, map[string]string{"key": "CORE"}, nil, `null`},
		{[]string{"architecture-sources", "--project", "CORE"}, "list-architecture-source", settingPage(map[string]any{"project": "CORE", "repo": "acme/widgets", "branch": "main", "enabled": true}), map[string]string{"key": "CORE"}, url.Values{"limit": {"200"}, "offset": {"0"}}, `[{"project":"CORE","repo":"acme/widgets","branch":"main","enabled":true}]`},
		{[]string{"spec-sources", "--project", "CORE"}, "list-spec-source", cmdtest.JSON([]map[string]any{{"project": "CORE", "repo": "acme/specs", "branch": "main", "enabled": true}}), map[string]string{"key": "CORE"}, nil, `[{"project":"CORE","repo":"acme/specs","branch":"main","enabled":true}]`},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{tc.step: {tc.reply}}}
			if err := runSetting(t, x, settingView, append([]string{"view"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 1 || x.Calls[0].Name != tc.step || !reflect.DeepEqual(x.Calls[0].In.Path, tc.path) && len(tc.path)+len(x.Calls[0].In.Path) != 0 ||
				!reflect.DeepEqual(x.Calls[0].In.Query, tc.query) && len(tc.query)+len(x.Calls[0].In.Query) != 0 {
				t.Fatalf("calls = %+v, want one %s with path %v and query %v", x.Calls, tc.step, tc.path, tc.query)
			}
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Composite {
				t.Fatalf("printed = %+v, want one composite result", x.Printed)
			}
			requireIndentedText(t, x.Printed[0].Text, tc.value)
			requireJSON(t, x.Printed[0].Body, fmt.Sprintf(`{"setting":%q,"value":%s}`, tc.args[0], tc.value))
		})
	}
}

func TestSettingViewReadsEveryPageOfProjects(t *testing.T) {
	var first []any
	for i := range 200 {
		first = append(first, map[string]any{"key": fmt.Sprintf("P%03d", i)})
	}
	core := map[string]any{"key": "CORE", "default_repository": "acme/widgets"}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-project": {
		cmdtest.JSON(map[string]any{"items": first, "total": 201}),
		cmdtest.JSON(map[string]any{"items": []any{first[199], core}, "total": 201}),
	}}}
	if err := runSetting(t, x, settingView, "view", "default-repository", "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 2 || x.Calls[0].In.Query.Get("offset") != "0" || x.Calls[1].In.Query.Get("offset") != "199" || x.Calls[1].In.Query.Get("limit") != "200" {
		t.Fatalf("calls = %+v, want pages of 200 rows at offsets 0 and 199", x.Calls)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed = %+v", x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, `{"setting":"default-repository","value":"acme/widgets"}`)
}

func TestSettingViewFailsForAProjectThatIsNotListed(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-project": {settingPage(map[string]any{"key": "OTHER"})}}}
	err := runSetting(t, x, settingView, "view", "proven-sessions", "--project", "CORE")
	if !strings.Contains(settingProblem(err), "Project CORE was not found.") || len(x.Printed) != 0 {
		t.Fatalf("error %v and printed %+v, want the failure Project CORE was not found.", err, x.Printed)
	}
}

func TestSettingViewRefusesBeforeARequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"delivery"}, "Unknown setting delivery."},
		{[]string{"delivery", "--dry-run"}, "Unknown setting delivery."},
		{[]string{"legion-daemon"}, "A project setting requires --project."},
		{[]string{"legion-daemon", "--project", "bad"}, "project is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE"},
		{[]string{"new-issue", "--project", "CORE"}, "new-issue is a deployment setting and takes no project."},
		{[]string{"architecture-sources/acme/widgets", "--project", "CORE"}, "view takes only a setting."},
	} {
		x := &cmdtest.Exec{Dry: len(tc.args) > 1 && tc.args[1] == "--dry-run"}
		requireSettingUsage(t, x, runSetting(t, x, settingView, append([]string{"view"}, tc.args...)...), tc.want)
	}
}

func TestSettingViewDryRunPrintsItsInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := runSetting(t, x, settingView, "view", "legion-daemon", "--project", "CORE", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 || x.SessionReads != 0 || len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Composite {
		t.Fatalf("dry run sent %v, read the session %d times and printed %+v", x.Names(), x.SessionReads, x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, `{"action":"get","setting":"legion-daemon","project":"CORE"}`)
}
