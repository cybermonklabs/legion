package projectcmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const projectCreatedBody = `{"key":"CORE","name":"Core","open_asks":0,"default_assignee":"alice@example.com","created_at":"2026-10-11T00:00:00Z"}`

func projectCreateExec(body string) *cmdtest.Exec {
	return &cmdtest.Exec{Place: projectTestOrigin, LinkBase: "http://dispatch.test", Replies: map[string][]cmdtest.Reply{
		"create-project": {{Status: 201, Body: []byte(body)}},
	}}
}

// TestProjectCreatePostsAsTheSessionAndPrintsTheProject follows today's dispatch_project
// (dispatch-execute.test.ts, "dispatch_project posts the key and name as this session and prints
// the created project"): one POST of key, name and the acting session, and the two lines of
// projects.ts projectCommand.
func TestProjectCreatePostsAsTheSessionAndPrintsTheProject(t *testing.T) {
	x := projectCreateExec(projectCreatedBody)
	if err := runProjectLeaf(t, x, projectCreate, "--key", "CORE", "--name", "Core"); err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) != 1 || names[0] != "create-project" {
		t.Fatalf("steps = %v, want [create-project]", names)
	}
	body := projectBodyOf(t, x.Calls[0])
	if body["key"] != "CORE" || body["name"] != "Core" {
		t.Errorf("body = %v, want key CORE and name Core", body)
	}
	if _, sent := body["default_assignee"]; sent {
		t.Errorf("body = %v, want no default_assignee when the flag is not given", body)
	}
	requireActor(t, body)
	printed := requireOnePrinted(t, x)
	want := "Created project CORE (Core) at 2026-10-11T00:00:00Z: http://dispatch.test/projects/CORE\n" +
		"Its unowned work lands on alice@example.com: a question without an explicit recipient on an issue nobody holds reaches them."
	if strings.TrimSuffix(printed.Text, "\n") != want {
		t.Errorf("text =\n%q\nwant\n%q", printed.Text, want)
	}
	if printed.Kind != clikit.Resource || !bytes.Equal(printed.Body, []byte(projectCreatedBody)) {
		t.Errorf("printed kind %q body %s, want the resource Dispatch answered, byte for byte", printed.Kind, printed.Body)
	}
}

// TestProjectCreateSendsTheDefaultAssignee: --default-assignee becomes the default_assignee
// member, as projects.ts sends defined("default_assignee", ...).
func TestProjectCreateSendsTheDefaultAssignee(t *testing.T) {
	x := projectCreateExec(projectCreatedBody)
	if err := runProjectLeaf(t, x, projectCreate, "--key", "CORE", "--name", "Core", "--default-assignee", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	if body := projectBodyOf(t, x.Calls[0]); body["default_assignee"] != "alice@example.com" {
		t.Errorf("body = %v, want default_assignee alice@example.com", body)
	}
}

// TestProjectCreateLeavesOutAnEmptyAssigneeAndNamesRecipients: an empty default_assignee in the
// answer names nobody (render-item.ts namedPerson), and write_recipients adds the Recipients line
// of results.ts withWriteRecipients.
func TestProjectCreateLeavesOutAnEmptyAssigneeAndNamesRecipients(t *testing.T) {
	x := projectCreateExec(`{"key":"CORE","name":"Core","default_assignee":"","created_at":"2026-10-11T00:00:00Z","write_recipients":{"known":true,"event_ids":[7],"items":[]}}`)
	if err := runProjectLeaf(t, x, projectCreate, "--key", "CORE", "--name", "Core"); err != nil {
		t.Fatal(err)
	}
	want := "Created project CORE (Core) at 2026-10-11T00:00:00Z: http://dispatch.test/projects/CORE\nRecipients: nobody."
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != want {
		t.Errorf("text =\n%q\nwant\n%q", got, want)
	}
}

// TestProjectCreateDryRunPrintsTheArguments: a dry run sends nothing and prints the parsed
// arguments as JSON, as today's dispatch prints JSON.stringify(parsed.args, null, 2).
func TestProjectCreateDryRunPrintsTheArguments(t *testing.T) {
	x := projectCreateExec(projectCreatedBody)
	x.Dry = true
	if err := runProjectLeaf(t, x, projectCreate, "--key", "CORE", "--name", "Core", "--default-assignee", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 {
		t.Fatalf("a dry run sent %v", x.Names())
	}
	want := "{\n  \"key\": \"CORE\",\n  \"name\": \"Core\",\n  \"default_assignee\": \"alice@example.com\"\n}"
	printed := requireOnePrinted(t, x)
	if strings.TrimSuffix(printed.Text, "\n") != want {
		t.Errorf("dry run printed text %q, want %q", printed.Text, want)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, printed.Body); err != nil || compact.String() != `{"key":"CORE","name":"Core","default_assignee":"alice@example.com"}` {
		t.Errorf("dry run printed body %q (%v), want the same arguments", printed.Body, err)
	}
}

// TestProjectCreatePassesARefusalThrough: Dispatch's refusal, such as PROJECT_EXISTS, is the
// command's failure as Dispatch gave it (dispatch-execute.test.ts, "dispatch_project names the
// server's code when the key is taken").
func TestProjectCreatePassesARefusalThrough(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "PROJECT_EXISTS", Error: "a project with this key already exists", Status: 409}}
	x := &cmdtest.Exec{Place: projectTestOrigin, Replies: map[string][]cmdtest.Reply{"create-project": {{Err: refusal}}}}
	err := runProjectLeaf(t, x, projectCreate, "--key", "CORE", "--name", "Core")
	if !errors.Is(err, refusal) {
		t.Fatalf("error = %v, want Dispatch's refusal", err)
	}
	if len(x.Printed) != 0 {
		t.Errorf("a refusal printed %d results", len(x.Printed))
	}
}

// TestProjectCreateNeedsKeyAndName: the key and the name are required arguments of
// dispatch_project, so a call without one sends nothing.
func TestProjectCreateNeedsKeyAndName(t *testing.T) {
	for _, args := range [][]string{{"--name", "Core"}, {"--key", "CORE"}} {
		x := projectCreateExec(projectCreatedBody)
		if err := runProjectLeaf(t, x, projectCreate, args...); err == nil || len(x.Calls) != 0 {
			t.Errorf("%v: error %v after %d steps, want a refusal before any step", args, err, len(x.Calls))
		}
	}
}
