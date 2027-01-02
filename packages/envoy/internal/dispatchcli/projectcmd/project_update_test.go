package projectcmd

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const projectPatchedBody = `{"key":"CORE","name":"Core","open_asks":0,"gated_steps":[],"default_repository":"acme/widgets","proven_sessions":true,"created_at":"2026-09-01T00:00:00Z","default_assignee":"new@example.com"}`

func projectUpdateExec() *cmdtest.Exec {
	return &cmdtest.Exec{Place: projectTestOrigin, Replies: map[string][]cmdtest.Reply{
		"update-project": {{Status: 200, Body: []byte(projectPatchedBody)}},
	}}
}

// TestProjectUpdateSendsOnlyTheFieldsItIsGiven is spec R19: each flag of project update KEY sends
// its field of PATCH /api/v2/projects/{key}, and a flag left out sends no field. The field values and
// the session query are today's dispatch config set and unset of the same settings
// (dispatch-config-shapes.test.ts, "set %j sends %s %s%s" and "round-trips the default repository
// and proven sessions"): the acting session goes in the query with default_assignee and with
// proven_sessions false.
func TestProjectUpdateSendsOnlyTheFieldsItIsGiven(t *testing.T) {
	session := url.Values{"session": {"session-1"}}
	for _, tc := range []struct {
		args   []string
		fields map[string]any
		query  url.Values
	}{
		{[]string{"--default-assignee", "new@example.com"}, map[string]any{"default_assignee": "new@example.com"}, session},
		{[]string{"--default-repository", "acme/widgets"}, map[string]any{"default_repository": "acme/widgets"}, nil},
		{[]string{"--default-repository", ""}, map[string]any{"default_repository": nil}, nil},
		{[]string{"--proven-sessions", "on"}, map[string]any{"proven_sessions": true}, nil},
		{[]string{"--proven-sessions", "off"}, map[string]any{"proven_sessions": false}, session},
		{
			[]string{"--default-repository", "acme/widgets", "--proven-sessions", "on"},
			map[string]any{"default_repository": "acme/widgets", "proven_sessions": true}, nil,
		},
	} {
		x := projectUpdateExec()
		if err := runProjectLeaf(t, x, projectUpdate, append([]string{"CORE"}, tc.args...)...); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if names := x.Names(); len(names) != 1 || names[0] != "update-project" {
			t.Fatalf("%v: steps = %v, want one update-project", tc.args, names)
		}
		call := x.Calls[0]
		if call.In.Path["key"] != "CORE" {
			t.Errorf("%v: path = %v, want key CORE", tc.args, call.In.Path)
		}
		if len(call.In.Query) != 0 || len(tc.query) != 0 {
			if !reflect.DeepEqual(call.In.Query, tc.query) {
				t.Errorf("%v: query = %v, want %v", tc.args, call.In.Query, tc.query)
			}
		}
		body := projectBodyOf(t, call)
		requireActor(t, body)
		delete(body, "actor")
		if !reflect.DeepEqual(body, tc.fields) {
			t.Errorf("%v: fields = %v, want %v", tc.args, body, tc.fields)
		}
	}
}

// TestProjectUpdatePrintsTheProjectAsJSON: today's config set of these settings prints the answer
// as JSON.stringify(payload, null, 2) (config.ts configCommand), and --json prints the answer's
// bytes.
func TestProjectUpdatePrintsTheProjectAsJSON(t *testing.T) {
	x := projectUpdateExec()
	if err := runProjectLeaf(t, x, projectUpdate, "CORE", "--default-assignee", "new@example.com"); err != nil {
		t.Fatal(err)
	}
	printed := requireOnePrinted(t, x)
	var want bytes.Buffer
	if err := json.Indent(&want, []byte(projectPatchedBody), "", "  "); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSuffix(printed.Text, "\n") != want.String() {
		t.Errorf("text =\n%s\nwant\n%s", printed.Text, want.String())
	}
	if printed.Kind != clikit.Resource || string(printed.Body) != projectPatchedBody {
		t.Errorf("printed kind %q body %s, want the resource Dispatch answered", printed.Kind, printed.Body)
	}
}

// TestProjectUpdateRefusesBeforeAnyRequest: a call with none of the three flags has no field to
// send (the server refuses an empty patch with INVALID_PROJECT, v2_projects.go patchProjectV2),
// --proven-sessions takes on or off (spec R19), and today's dispatch refuses to clear
// default-assignee with exit 2 (dispatch-config-shapes.test.ts, "sets a default assignee but
// refuses to clear it").
func TestProjectUpdateRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"CORE"}, "--default-assignee"},
		{[]string{"CORE", "--proven-sessions", "true"}, "--proven-sessions"},
		{[]string{"CORE", "--default-assignee", ""}, "--default-assignee"},
	} {
		x := projectUpdateExec()
		requireProjectUsage(t, x, runProjectLeaf(t, x, projectUpdate, tc.args...), tc.want)
	}
}

// TestProjectUpdateDryRunPrintsTheArguments: a dry run sends nothing and prints the parsed
// arguments, each under its tool argument's name.
func TestProjectUpdateDryRunPrintsTheArguments(t *testing.T) {
	x := projectUpdateExec()
	x.Dry = true
	if err := runProjectLeaf(t, x, projectUpdate, "CORE", "--proven-sessions", "off"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 {
		t.Fatalf("a dry run sent %v", x.Names())
	}
	want := "{\n  \"project\": \"CORE\",\n  \"proven_sessions\": \"off\"\n}"
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != want {
		t.Errorf("dry run printed %q, want %q", got, want)
	}
}
