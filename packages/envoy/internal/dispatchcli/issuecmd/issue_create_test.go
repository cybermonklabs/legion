package issuecmd

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

const decisionSupport = "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document."

const architectureAction = "Review the `using-dispatch` skill to attach it to the parts it changes or mark it as non-architectural with a reason."

func created(status int, body string) cmdtest.Reply {
	return cmdtest.Reply{Status: status, Body: []byte(body)}
}

func TestIssueCreateSendsEachFlagOnce(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"Native workspace","assignee":"ana@example.com","repo":"acme/app","due_date":"2027-01-05","components":{"mode":"none","reason":"docs only"}}`)},
	}}
	err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "Native workspace", "--parent", "DSP-1",
		"--needs", "DSP-2", "--needs", "OPS-3", "--advance", "p-1", "--external", "acme/app#4", "--force",
		"--spec", "Build it.", "--priority", "1", "--assignee", "ana@example.com",
		"--components-json", `{"mode":"none","reason":"docs only"}`, "--repo", "acme/app", "--due-date", "2027-01-05",
		"--label", "ui", "--label", "infra")
	if err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "create-issue")
	in := x.Calls[0].In
	if len(in.Path) != 0 || len(in.Query) != 0 {
		t.Fatalf("create sent path %v and query %v, want none", in.Path, in.Query)
	}
	requireBody(t, in.Body, `{"project":"DSP","title":"Native workspace","parent":"DSP-1","needs":["DSP-2","OPS-3"],`+
		`"advances":["p-1"],"external":"acme/app#4","force":true,"spec":"Build it.","priority":1,"assignee":"ana@example.com",`+
		`"components":{"mode":"none","reason":"docs only"},"repo":"acme/app","due_date":"2027-01-05","labels":["ui","infra"],"actor":`+placeActor+`}`)
	text := printedText(t, x)
	first := "Created DSP-9: Native workspace → https://dispatch.example/issues/DSP-9; assigned to ana@example.com"
	lines := strings.Split(text, "\n")
	if lines[0] != first {
		t.Fatalf("first line %q, want %q", lines[0], first)
	}
	if !reflect.DeepEqual(x.WrittenLines, []string{first}) {
		t.Fatalf("write line %q, want %q before the advice", x.WrittenLines, first)
	}
	if !strings.Contains(text, "\n"+decisionSupport) {
		t.Fatalf("a new issue's text lacks the decision-support line: %q", text)
	}
}

func TestIssueCreatePrintsTheServersBytes(t *testing.T) {
	answer := `{"key":"DSP-9","project":"DSP","title":"T","assignee":null,"repo":null,"due_date":null,"components":{"mode":"none","reason":"r"}}`
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"create-issue": {created(http.StatusCreated, answer)}}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T"); err != nil {
		t.Fatal(err)
	}
	text := printedText(t, x)
	if got := string(x.Printed[0].Body); got != answer {
		t.Fatalf("printed body %s, want the server's bytes %s", got, answer)
	}
	if first := strings.Split(text, "\n")[0]; first != "Created DSP-9: T → https://dispatch.example/issues/DSP-9; unassigned" {
		t.Fatalf("first line %q, want the unassigned suffix", first)
	}
}

func TestIssueCreateClearsListsAndTheDueDate(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","due_date":null,"components":{"mode":"none","reason":"r"}}`)},
	}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T", "--clear-advances", "--clear-labels", "--clear-due-date", "--force=false"); err != nil {
		t.Fatal(err)
	}
	requireBody(t, x.Calls[0].In.Body, `{"project":"DSP","title":"T","advances":[],"force":false,"due_date":null,"labels":[],"actor":`+placeActor+`}`)
}

func TestIssueCreateReadsTitleAndSpecFiles(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Files: map[string][]byte{"title.txt": []byte("From a file"), "-": []byte("Spec from stdin.\n")},
		Replies: map[string][]cmdtest.Reply{"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"From a file","components":{"mode":"none"}}`)}}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title-file", "title.txt", "--spec-file", "-"); err != nil {
		t.Fatal(err)
	}
	requireBody(t, x.Calls[0].In.Body, `{"project":"DSP","title":"From a file","spec":"Spec from stdin.\n","actor":`+placeActor+`}`)
}

func TestIssueCreateAlreadyHeldCreatesNothing(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusOK, `{"key":"DSP-4","project":"DSP","title":"acme/app#4","components":{"mode":"none","reason":"r"}}`)},
	}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "acme/app#4", "--external", "acme/app#4"); err != nil {
		t.Fatal(err)
	}
	text := printedText(t, x)
	if text != "Dispatch already holds DSP-4: acme/app#4 → https://dispatch.example/issues/DSP-4; nothing was created" {
		t.Fatalf("text %q, want the held line alone, with no related check", text)
	}
}

func TestIssueCreateNamesTheTopicToSubscribe(t *testing.T) {
	x := &cmdtest.Exec{Place: place, TopicsKnown: true, Topics: []string{"notifications.role.reviewer"}, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"none","reason":"r"}}`)},
	}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T"); err != nil {
		t.Fatal(err)
	}
	want := "Created DSP-9: T → https://dispatch.example/issues/DSP-9 (not subscribed to DSP-9; envoy_subscribe notifications.dispatch.issue.DSP.DSP-9.> for every event on it)"
	if first := strings.Split(printedText(t, x), "\n")[0]; first != want {
		t.Fatalf("first line %q, want %q", first, want)
	}
}

func TestIssueCreateArchitectureGuidance(t *testing.T) {
	answer := `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"inherit","ids":[]}}`
	for _, tc := range []struct {
		name  string
		page  cmdtest.Reply
		want  string
		lines int
	}{
		{"model", cmdtest.JSON(map[string]any{"items": []map[string]string{{"repo": "acme/app"}}, "total": 1}),
			"Project DSP has an architecture model, but this issue is not linked to any of its current components. " + architectureAction, 1},
		{"no total", cmdtest.JSON(map[string]any{"items": []map[string]string{{"repo": "acme/app"}}}),
			"Could not check whether project DSP has an architecture model: Dispatch returned an invalid list. " + architectureAction, 1},
		{"no model", cmdtest.JSON(map[string]any{"items": []any{}, "total": 0}), "", 0},
		{"unread", cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "FORBIDDEN", Detail: "not allowed"}}},
			"Could not check whether project DSP has an architecture model: not allowed. " + architectureAction, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
				"create-issue":             {created(http.StatusCreated, answer)},
				"list-architecture-source": {tc.page},
			}}
			if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T"); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "create-issue", "list-architecture-source")
			read := x.Calls[1].In
			if read.Path["key"] != "DSP" || !reflect.DeepEqual(read.Query, url.Values{"limit": {"200"}, "offset": {"0"}}) {
				t.Fatalf("architecture read %+v, want project DSP with limit 200 offset 0", read)
			}
			text := printedText(t, x)
			got := strings.Count(text, "architecture model")
			if got != tc.lines || (tc.want != "" && !strings.HasSuffix(text, "\n"+tc.want)) {
				t.Fatalf("text %q, want last line %q", text, tc.want)
			}
		})
	}
}

func TestIssueCreateReadsNoArchitectureForNamedComponents(t *testing.T) {
	for _, components := range []string{`{"mode":"explicit","ids":["api"]}`, `{"mode":"none","reason":"docs"}`} {
		x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
			"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","components":`+components+`}`)},
		}}
		if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T"); err != nil {
			t.Fatal(err)
		}
		requireNames(t, x, "create-issue")
	}
}

func TestIssueCreateAppendsTheRecipientsLine(t *testing.T) {
	answer := `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"none","reason":"r"},"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"person","id":"ana@example.com","state":"inbox"}]}}`
	line, ok := recipients.Line([]byte(answer))
	if !ok {
		t.Fatal("the fixture holds no write_recipients the shared line reads")
	}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"create-issue": {created(http.StatusCreated, answer)}}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T"); err != nil {
		t.Fatal(err)
	}
	if text := printedText(t, x); !strings.HasSuffix(text, "\n"+line) {
		t.Fatalf("text %q, want the Recipients line %q last", text, line)
	}
}

func TestIssueCreateRefusesUnsavedFields(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"none"}}`)},
	}}
	err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T", "--repo", "acme/app")
	requireFailure(t, err, "SERVER_TOO_OLD", "Dispatch created DSP-9 without its repository: this Dispatch server predates repository fields, so acme/app was not saved; upgrade the server")
	if len(x.Printed) != 0 {
		t.Fatalf("printed %+v after the refusal", x.Printed)
	}
	x = &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"none"}}`)},
	}}
	err = runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T", "--due-date", "2027-01-05")
	requireFailure(t, err, "SERVER_TOO_OLD", "Dispatch created DSP-9 without its due date: this Dispatch server predates due dates, so 2027-01-05 was not saved; upgrade the server")
}

func TestIssueCreateRefusesRetiredBlockedBy(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--blocked-by", "DSP-2"}, "--needs KEY2"},
		{[]string{"--clear-blocked-by"}, "dispatch issue update KEY --remove-needs KEY2"},
	} {
		x := &cmdtest.Exec{Place: place}
		err := runLeaf(t, x, append([]string{"issue", "create", "--project", "DSP", "--title", "T"}, tc.args...)...)
		requireUsageWithoutCall(t, x, err, tc.want)
	}
}

func TestIssueCreateUsageRefusals(t *testing.T) {
	long := strings.Repeat("\U0001F600", 500) + "x"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no project", []string{"--title", "T"}, "--project"},
		{"empty project", []string{"--project", "", "--title", "T"}, "--project"},
		{"no title", []string{"--project", "DSP"}, "--title"},
		{"title over 1000 units", []string{"--project", "DSP", "--title", long}, "1,000"},
		{"priority", []string{"--project", "DSP", "--title", "T", "--priority", "4"}, "--priority"},
		{"operand", []string{"DSP-1", "--project", "DSP", "--title", "T"}, "operand"},
		{"components", []string{"--project", "DSP", "--title", "T", "--components-json", "[1]"}, "--components-json"},
		{"blank needs", []string{"--project", "DSP", "--title", "T", "--needs", ""}, "--needs"},
		{"long label", []string{"--project", "DSP", "--title", "T", "--label", strings.Repeat("a", 41)}, "--label"},
		{"two stdin", []string{"--project", "DSP", "--title-file", "-", "--spec-file", "-"}, "stdin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Files: map[string][]byte{"-": []byte("x")}}
			err := runLeaf(t, x, append([]string{"issue", "create"}, tc.args...)...)
			requireUsageWithoutCall(t, x, err, tc.want)
		})
	}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"create-issue": {created(http.StatusCreated, `{"key":"DSP-9","project":"DSP","title":"T","components":{"mode":"none"}}`)},
	}}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", strings.Repeat("\U0001F600", 500)); err != nil {
		t.Fatalf("a title of 1,000 UTF-16 units was refused: %v", err)
	}
}

func TestIssueCreateDryRunSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Dry: true}
	if err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "T", "--needs", "DSP-2"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x)
	if len(x.Printed) != 1 {
		t.Fatalf("printed %+v, want the parsed input", x.Printed)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(x.Printed[0].Text), &parsed); err != nil {
		t.Fatalf("dry run printed %q, not JSON: %v", x.Printed[0].Text, err)
	}
	if !reflect.DeepEqual(parsed, map[string]any{"project": "DSP", "title": "T", "needs": []any{"DSP-2"}}) {
		t.Fatalf("dry run printed %v", parsed)
	}
}

func TestIssueCreateDuplicateRefusal(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "POSSIBLE_DUPLICATE", Status: 409, Detail: "near copy"}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"create-issue": {{Err: refusal}}}}
	err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "Native workspace")
	if err == nil || len(x.Printed) != 0 {
		t.Fatalf("a duplicate refusal returned %v and printed %+v", err, x.Printed)
	}
	requireNames(t, x, "create-issue")
}

func TestIssueCreateDuplicateRefusalNamesTheCandidatesOfTheBody(t *testing.T) {
	body := `{"code":"POSSIBLE_DUPLICATE","status":409,"detail":"near copy","candidates":[` +
		`{"key":"DSP-4","title":"Native workspaces","status":"todo","snippet":"s","shared_terms":2,"href":"/issues/DSP-4"},` +
		`{"key":"DSP-7","title":"Workspace in Go","status":"in_progress","snippet":"s","shared_terms":1,"href":"/issues/DSP-7"}]}`
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "POSSIBLE_DUPLICATE", Status: 409, Detail: "near copy"}, Body: []byte(body), Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"create-issue": {{Err: refusal}}}}
	err := runLeaf(t, x, "issue", "create", "--project", "DSP", "--title", "Native workspace")
	want := strings.Join([]string{
		`Not created: "Native workspace" is a near copy of an open issue.`,
		"DSP-4 [todo] Native workspaces → https://dispatch.example/issues/DSP-4",
		"DSP-7 [in_progress] Workspace in Go → https://dispatch.example/issues/DSP-7",
		"Read each issue above. If one is the same work, fold this into it by the duplicate rule of skill://using-dispatch.",
		"If none is, run dispatch issue create again with --force, and write in the new issue's spec why it is not each issue named here.",
	}, "\n")
	failure := requireFailure(t, err, "POSSIBLE_DUPLICATE", want)
	if failure.Problem.Detail != want || failure.Problem.Status != 409 || failure.Problem.Applied != clikit.AppliedNo || len(x.Printed) != 0 {
		t.Fatalf("problem %+v, printed %+v", failure.Problem, x.Printed)
	}
	printed, err := json.Marshal(failure.Problem)
	if err != nil {
		t.Fatal(err)
	}
	var problem struct {
		Code       string            `json:"code"`
		Candidates []json.RawMessage `json:"candidates"`
	}
	if json.Unmarshal(printed, &problem) != nil || problem.Code != "POSSIBLE_DUPLICATE" || len(problem.Candidates) != 2 || !strings.Contains(string(problem.Candidates[1]), `"key":"DSP-7"`) {
		t.Fatalf("the --json problem %s does not keep the server's candidates", printed)
	}
	requireNames(t, x, "create-issue")
}
