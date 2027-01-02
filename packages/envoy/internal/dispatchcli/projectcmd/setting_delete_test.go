package projectcmd

import (
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestSettingDeleteSendsEachSettingWithTheActingSession(t *testing.T) {
	actor := `{"actor":` + settingActorJSON + `}`
	for _, tc := range []struct {
		args  []string
		step  string
		path  map[string]string
		query url.Values
		body  string
	}{
		{[]string{"legion-daemon", "--project", "CORE"}, "delete-legion-daemon", map[string]string{"key": "CORE"}, nil, actor},
		{[]string{"architecture-sources/acme/widgets", "--project", "CORE"}, "delete-architecture-source", map[string]string{"key": "CORE", "owner": "acme", "repo": "widgets"}, nil, actor},
		{[]string{"spec-sources/acme/widgets", "--project", "CORE"}, "delete-spec-source", map[string]string{"key": "CORE", "owner": "acme", "repo": "widgets"}, url.Values{"session": {"config-cli-session"}}, ""},
		{[]string{"new-issue"}, "delete-new-issue", nil, nil, actor},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{tc.step: {{Status: 204}}}}
			if err := runSetting(t, x, settingDelete, append([]string{"delete"}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 1 || x.Calls[0].Name != tc.step ||
				!reflect.DeepEqual(x.Calls[0].In.Path, tc.path) && len(tc.path)+len(x.Calls[0].In.Path) != 0 ||
				!reflect.DeepEqual(x.Calls[0].In.Query, tc.query) && len(tc.query)+len(x.Calls[0].In.Query) != 0 {
				t.Fatalf("calls = %+v, want one %s with path %v and query %v", x.Calls, tc.step, tc.path, tc.query)
			}
			if tc.body == "" {
				if x.Calls[0].In.Body != nil {
					t.Errorf("body = %#v, want none", x.Calls[0].In.Body)
				}
			} else {
				requireJSON(t, x.Calls[0].In.Body, tc.body)
			}
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Composite {
				t.Fatalf("printed = %+v, want one composite result", x.Printed)
			}
			requireIndentedText(t, x.Printed[0].Text, `null`)
			requireJSON(t, x.Printed[0].Body, `{"setting":"`+tc.args[0]+`","value":null}`)
		})
	}
}

func TestSettingDeleteKeepsWriteRecipientsOfANegotiatedAnswer(t *testing.T) {
	const payload = `{"value":null,"write_recipients":{"known":true,"items":[],"event_ids":[]}}`
	x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{"delete-legion-daemon": {{Status: 200, Body: []byte(payload)}}}}
	if err := runSetting(t, x, settingDelete, "delete", "legion-daemon", "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed = %+v", x.Printed)
	}
	requireIndentedText(t, x.Printed[0].Text, payload)
	requireJSON(t, x.Printed[0].Body, `{"setting":"legion-daemon","value":null,"write_recipients":{"known":true,"items":[],"event_ids":[]}}`)
}

func TestSettingDeleteRefusesAnEmpty200InsteadOfA204(t *testing.T) {
	x := &cmdtest.Exec{Place: settingPlace, Replies: map[string][]cmdtest.Reply{"delete-legion-daemon": {{Status: 200}, {Status: 200}}}}
	err := runSetting(t, x, settingDelete, "delete", "legion-daemon", "--project", "CORE")
	requireUnknownOutcome(t, x, err, "may have", "200")
	if len(x.Calls) != 1 {
		t.Errorf("calls = %v, want one write and no retry", x.Names())
	}
}

func TestSettingDeleteRefusesBeforeARequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"delivery"}, "Unknown setting delivery."},
		{[]string{"legion-daemon"}, "A project setting requires --project."},
		{[]string{"legion-daemon", "--project", "bad"}, "project is not a project key"},
		{[]string{"new-issue", "--project", "CORE"}, "new-issue is a deployment setting and takes no project."},
		{[]string{"gated-steps", "--project", "CORE"}, "gated-steps is read-only: the daemon publishes its configured steps at every boot."},
		{[]string{"architecture-sources", "--project", "CORE"}, "Use architecture-sources/owner/name to name a source."},
		{[]string{"spec-sources/acme/..", "--project", "CORE"}, "Use spec-sources/owner/name to name a source."},
		{[]string{"new-issue/extra"}, "Unexpected path after new-issue."},
		{[]string{"default-assignee", "--project", "CORE"}, "--default-assignee"},
		{[]string{"default-repository", "--project", "CORE"}, "--default-repository"},
		{[]string{"proven-sessions", "--project", "CORE"}, "--proven-sessions on|off"},
	} {
		x := &cmdtest.Exec{Place: settingPlace}
		err := runSetting(t, x, settingDelete, append([]string{"delete"}, tc.args...)...)
		requireSettingUsage(t, x, err, tc.want)
	}
}

func TestSettingDeleteDryRunPrintsItsInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := runSetting(t, x, settingDelete, "delete", "legion-daemon", "--project", "CORE", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 || x.SessionReads != 0 || len(x.Printed) != 1 {
		t.Fatalf("dry run sent %v, read the session %d times and printed %+v", x.Names(), x.SessionReads, x.Printed)
	}
	requireJSON(t, x.Printed[0].Body, `{"action":"unset","setting":"legion-daemon","project":"CORE"}`)
}
