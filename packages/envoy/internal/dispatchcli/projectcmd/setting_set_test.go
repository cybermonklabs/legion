package projectcmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestSettingSetSendsEachSettingWithTheActingSession(t *testing.T) {
	daemon := `{"project":"CORE","state_url":"https://daemon.internal.example"}`
	source := `{"project":"CORE","repo":"acme/widgets","branch":"main","enabled":true}`
	for _, tc := range []struct {
		args []string
		step string
		path map[string]string
		body string
		rep  string
	}{
		{[]string{"legion-daemon", "https://daemon.internal.example", "--project", "CORE"}, "set-legion-daemon", map[string]string{"key": "CORE"},
			`{"state_url":"https://daemon.internal.example","actor":` + settingActorJSON + `}`, daemon},
		{[]string{"architecture-sources/acme/widgets", "main", "--project", "CORE"}, "set-architecture-source", map[string]string{"key": "CORE", "owner": "acme", "repo": "widgets"},
			`{"branch":"main","actor":` + settingActorJSON + `}`, source},
		{[]string{"spec-sources/acme/widgets", "main", "--project", "CORE"}, "set-spec-source", map[string]string{"key": "CORE", "owner": "acme", "repo": "widgets"},
			`{"branch":"main","actor":` + settingActorJSON + `}`, source},
		{[]string{"new-issue", `{"label":"triage","session":"ses-9"}`}, "set-new-issue", nil,
			`{"label":"triage","session":"ses-9","actor":` + settingActorJSON + `}`, `{"label":"triage","session":"ses-9"}`},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{tc.step: {{Status: 200, Body: []byte(tc.rep)}}}}
			if err := runSetting(t, x, settingSet, append([]string{"set"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 1 || x.Calls[0].Name != tc.step || len(x.Calls[0].In.Query) != 0 ||
				!reflect.DeepEqual(x.Calls[0].In.Path, tc.path) && len(tc.path)+len(x.Calls[0].In.Path) != 0 {
				t.Fatalf("calls = %+v, want one %s with path %v", x.Calls, tc.step, tc.path)
			}
			requireJSON(t, x.Calls[0].In.Body, tc.body)
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Composite {
				t.Fatalf("printed = %+v, want one composite result", x.Printed)
			}
			requireIndentedText(t, x.Printed[0].Text, tc.rep)
			requireJSON(t, x.Printed[0].Body, `{"setting":"`+tc.args[0]+`","value":`+tc.rep+`}`)
		})
	}
}

func TestSettingSetKeepsWriteRecipientsBesideTheValue(t *testing.T) {
	const payload = `{"project":"CORE","state_url":"https://daemon.internal.example","write_recipients":{"known":true,"items":[],"event_ids":[]}}`
	x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{"set-legion-daemon": {{Status: 200, Body: []byte(payload)}}}}
	if err := runSetting(t, x, settingSet, "set", "legion-daemon", "https://daemon.internal.example", "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed = %+v", x.Printed)
	}
	requireIndentedText(t, x.Printed[0].Text, payload)
	requireJSON(t, x.Printed[0].Body, `{"setting":"legion-daemon","value":{"project":"CORE","state_url":"https://daemon.internal.example"},"write_recipients":{"known":true,"items":[],"event_ids":[]}}`)
}

func TestSettingSetReportsAnUnexpectedAnswerAsAWriteThatMayHaveLanded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply cmdtest.Reply
		wants []string
	}{
		{"html", cmdtest.Reply{Status: 200, Body: []byte("<html>sign in</html>")}, []string{"may have"}},
		{"invalid json", cmdtest.Reply{Status: 200, Body: []byte("{")}, []string{"may have"}},
		{"empty 200", cmdtest.Reply{Status: 200}, []string{"may have"}},
		{"json 202", cmdtest.Reply{Status: 202, Body: []byte(`{"accepted":true}`)}, []string{"202", "may have"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{"set-legion-daemon": {tc.reply, tc.reply}}}
			err := runSetting(t, x, settingSet, "set", "legion-daemon", "https://daemon.internal.example", "--project", "CORE")
			requireUnknownOutcome(t, x, err, tc.wants...)
			if len(x.Calls) != 1 {
				t.Errorf("calls = %v, want one write and no retry", x.Names())
			}
		})
	}
}

func TestSettingSetReportsTheServersRefusal(t *testing.T) {
	const text = "this request's credential does not hold the settings scope, which this route requires"
	x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{"set-legion-daemon": {settingRefusal("OAUTH_SCOPE_REQUIRED", text, 403)}}}
	err := runSetting(t, x, settingSet, "set", "legion-daemon", "https://daemon.internal.example", "--project", "CORE")
	if problem := settingProblem(err); !strings.Contains(problem, "OAUTH_SCOPE_REQUIRED") || !strings.Contains(problem, text) || len(x.Printed) != 0 {
		t.Fatalf("error %q and printed %+v, want the server's refusal and nothing printed", problem, x.Printed)
	}
}

func TestSettingSetRefusesBeforeARequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"not-a-setting", "value", "--project", "CORE"}, "Unknown setting not-a-setting."},
		{[]string{"delivery", "{}"}, "Unknown setting delivery."},
		{[]string{"unknown-setting", "value", "--project", "CORE", "--dry-run"}, "Unknown setting unknown-setting."},
		{[]string{"legion-daemon", "https://daemon.internal.example"}, "A project setting requires --project."},
		{[]string{"legion-daemon", "https://daemon.internal.example", "--project", "bad"}, "project is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE"},
		{[]string{"legion-daemon/extra", "https://daemon.internal.example", "--project", "CORE"}, "Unexpected path after legion-daemon."},
		{[]string{"architecture-sources/owner/repo", "  ", "--project", "CORE"}, "A source branch must not be blank."},
		{[]string{"architecture-sources/owner/repo", "  ", "--project", "CORE", "--dry-run"}, "A source branch must not be blank."},
		{[]string{"spec-sources/owner/invalid name", "main", "--project", "CORE"}, "Use spec-sources/owner/name to name a source."},
		{[]string{"architecture-sources", "main", "--project", "CORE"}, "Use architecture-sources/owner/name to name a source."},
		{[]string{"gated-steps", "[]", "--project", "CORE"}, "gated-steps is read-only: the daemon publishes its configured steps at every boot."},
		{[]string{"new-issue", "[]"}, "Expected a JSON object."},
		{[]string{"new-issue", "{"}, "Expected valid JSON."},
		{[]string{"new-issue", `{"label":"a","session":"b","extra":1}`}, `"extra" is no field of new-issue, which takes label, session.`},
		{[]string{"new-issue", `{"label":1,"session":"b"}`}, "Expected a JSON object with string label and session."},
		{[]string{"new-issue", `{"label":"a","session":"b"}`, "--project", "CORE"}, "new-issue is a deployment setting and takes no project."},
		{[]string{"default-assignee", "alice", "--project", "CORE"}, "--default-assignee"},
		{[]string{"default-repository", "acme/widgets", "--project", "CORE"}, "--default-repository"},
		{[]string{"proven-sessions", "true", "--project", "CORE"}, "--proven-sessions on|off"},
		{[]string{"legion-daemon", "--project", "CORE"}, "VALUE"},
	} {
		x := &cmdtest.Exec{Place: settingPlace, Dry: tc.args[len(tc.args)-1] == "--dry-run"}
		err := runSetting(t, x, settingSet, append([]string{"set"}, tc.args...)...)
		requireSettingUsage(t, x, err, tc.want)
		if strings.HasPrefix(tc.want, "--default") || strings.HasPrefix(tc.want, "--proven") {
			requireSettingUsage(t, x, err, "project update")
		}
	}
}

func TestSettingSetRefusesAValueThatDispatchCannotStore(t *testing.T) {
	x := &cmdtest.Exec{Place: settingPlace}
	err := runSetting(t, x, settingSet, "set", "legion-daemon", "https://daemon\xff.example", "--project", "CORE")
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != clikit.Failed || failure.Problem.Code != "INVALID_UTF8" || len(x.Calls) != 0 {
		t.Fatalf("error = %#v with calls %v, want exit 1 INVALID_UTF8 and no request", err, x.Names())
	}
}

func TestSettingSetDryRunPrintsItsInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := runSetting(t, x, settingSet, "set", "legion-daemon", "https://daemon.internal.example", "--project", "CORE", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 || x.SessionReads != 0 || len(x.Printed) != 1 {
		t.Fatalf("dry run sent %v, read the session %d times and printed %+v", x.Names(), x.SessionReads, x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, `{"action":"set","setting":"legion-daemon","value":"https://daemon.internal.example","project":"CORE"}`)
}
