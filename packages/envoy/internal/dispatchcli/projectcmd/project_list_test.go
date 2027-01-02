package projectcmd

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const projectListPage = `{"items":[{"key":"CORE","name":"Core","open_asks":0,"gated_steps":[],"proven_sessions":true,"created_at":"2026-09-01T00:00:00Z"},` +
	`{"key":"OPS","name":"Ops","open_asks":0,"gated_steps":[],"proven_sessions":false,"created_at":"2026-09-01T00:00:00Z"}],"total":2,"limit":50,"offset":0}`

func projectListExec(bodies ...string) *cmdtest.Exec {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{}}
	for _, body := range bodies {
		x.Replies["list-project"] = append(x.Replies["list-project"], cmdtest.Reply{Status: 200, Body: []byte(body)})
	}
	return x
}

// TestProjectListPrintsOneLinePerProject: the lines of today's dispatch projects
// (dispatch-command-execute.test.ts, "dispatch projects prints proven sessions on only for a project
// whose row has it"), read from one bounded page: the server's default page of 50 rows
// (routing.DefaultListLimit), as parent R19 part (2) asks of a list.
func TestProjectListPrintsOneLinePerProject(t *testing.T) {
	x := projectListExec(projectListPage)
	if err := runProjectLeaf(t, x, projectList); err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) != 1 || names[0] != "list-project" {
		t.Fatalf("steps = %v, want one list-project", names)
	}
	if want := (url.Values{"limit": {"50"}}); !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	printed := requireOnePrinted(t, x)
	if got := strings.TrimSuffix(printed.Text, "\n"); got != "CORE Core proven sessions on\nOPS Ops" {
		t.Errorf("text = %q", got)
	}
	if printed.Kind != clikit.List || string(printed.Body) != projectListPage {
		t.Errorf("printed kind %q body %s, want Dispatch's page byte for byte", printed.Kind, printed.Body)
	}
}

// TestProjectListWithNoProjects prints today's "No projects." (dispatch-execute.test.ts).
func TestProjectListWithNoProjects(t *testing.T) {
	x := projectListExec(`{"items":[],"total":0,"limit":50,"offset":0}`)
	if err := runProjectLeaf(t, x, projectList); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != "No projects." {
		t.Errorf("text = %q, want No projects.", got)
	}
}

// TestProjectListNamesTheNextPage: a page that does not reach the end of the list ends with the
// line today's paged search gives, "Next page: offset N." (search-answer.ts).
func TestProjectListNamesTheNextPage(t *testing.T) {
	x := projectListExec(`{"items":[{"key":"DOC","name":"Docs"},{"key":"OPS","name":"Ops"}],"total":5,"limit":2,"offset":2}`)
	if err := runProjectLeaf(t, x, projectList, "--limit", "2", "--offset", "2"); err != nil {
		t.Fatal(err)
	}
	if want := (url.Values{"limit": {"2"}, "offset": {"2"}}); !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != "DOC Docs\nOPS Ops\nNext page: offset 4." {
		t.Errorf("text = %q", got)
	}
}

// TestProjectListRefusesABadPage: the server pages from 1 to 200 rows (routing.MaxListLimit) and
// from offset 0, so another value is refused before any request.
func TestProjectListRefusesABadPage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--limit", "0"}, "--limit"},
		{[]string{"--limit", "201"}, "--limit"},
		{[]string{"--offset", "-1"}, "--offset"},
		{[]string{"--all", "--limit", "10"}, "--all"},
	} {
		x := projectListExec(projectListPage)
		requireProjectUsage(t, x, runProjectLeaf(t, x, projectList, tc.args...), tc.want)
	}
}

// TestProjectListAllReadsEveryRow: --all reads the whole list as today's dispatch projects does
// (dispatch-http.ts listProjects, whole-list.ts everyRow): pages of 200 rows, each page after the
// first starting at the last row of the page before, and prints {"items", "total"}.
func TestProjectListAllReadsEveryRow(t *testing.T) {
	rows := make([]map[string]any, 201)
	for i := range rows {
		rows[i] = map[string]any{"key": fmt.Sprintf("P%03d", i), "name": fmt.Sprintf("Project %d", i), "proven_sessions": false}
	}
	page := func(items []map[string]any) string {
		data, err := json.Marshal(map[string]any{"items": items, "total": len(rows)})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	x := projectListExec(page(rows[:200]), page(rows[199:]))
	if err := runProjectLeaf(t, x, projectList, "--all"); err != nil {
		t.Fatal(err)
	}
	var queries []url.Values
	for _, call := range x.Calls {
		queries = append(queries, call.In.Query)
	}
	want := []url.Values{{"limit": {"200"}, "offset": {"0"}}, {"limit": {"200"}, "offset": {"199"}}}
	if !reflect.DeepEqual(queries, want) {
		t.Fatalf("queries = %v, want %v", queries, want)
	}
	printed := requireOnePrinted(t, x)
	var whole struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(printed.Body, &whole); err != nil || len(whole.Items) != 201 || whole.Total != 201 || whole.Items[200]["key"] != "P200" {
		t.Fatalf("printed body holds %d rows of total %d (%v), want the 201 rows once each", len(whole.Items), whole.Total, err)
	}
	lines := strings.Split(strings.TrimSuffix(printed.Text, "\n"), "\n")
	if len(lines) != 201 || lines[0] != "P000 Project 0" || lines[200] != "P200 Project 200" {
		t.Errorf("text has %d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}

// TestProjectListDryRunSendsNothing: a dry run prints the parsed arguments and reads nothing.
func TestProjectListDryRunSendsNothing(t *testing.T) {
	x := projectListExec(projectListPage)
	x.Dry = true
	if err := runProjectLeaf(t, x, projectList); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 || len(x.Printed) != 1 {
		t.Fatalf("a dry run sent %v and printed %d results", x.Names(), len(x.Printed))
	}
}
