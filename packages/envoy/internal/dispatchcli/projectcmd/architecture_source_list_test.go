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

func architectureListedSource(overrides map[string]any) map[string]any {
	source := map[string]any{
		"project": "CORE", "repo": "acme/infra", "branch": "main", "enabled": true,
		"created_by": map[string]any{"kind": "user", "login": "sjawhar"}, "created_at": "2026-09-01T00:00:00Z",
		"last_sync_at": "2026-09-01T00:00:00Z", "last_commit": "abc1234", "last_error": nil, "components": 3,
	}
	for k, v := range overrides {
		source[k] = v
	}
	return source
}

func architectureSourcePage(t *testing.T, total, limit, offset int, sources ...map[string]any) string {
	t.Helper()
	if sources == nil {
		sources = []map[string]any{}
	}
	body, err := json.Marshal(map[string]any{"items": sources, "total": total, "limit": limit, "offset": offset})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func architectureSourceListExec(bodies ...string) *cmdtest.Exec {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{}}
	for _, body := range bodies {
		x.Replies["list-architecture-source"] = append(x.Replies["list-architecture-source"], cmdtest.Reply{Status: 200, Body: []byte(body)})
	}
	return x
}

// TestArchitectureSourceListPrintsEachSource follows today's dispatch_architecture_source list
// (dispatch-command-execute.test.ts, "list prints each source's commit, components and last error,
// in the order Dispatch answered"), read from one bounded page of the server's default 50 rows, as
// parent R19 part (2) asks of a list.
func TestArchitectureSourceListPrintsEachSource(t *testing.T) {
	page := architectureSourcePage(t, 3, 50, 0,
		architectureListedSource(nil),
		architectureListedSource(map[string]any{"repo": "acme/app", "branch": "release", "last_commit": "c0ffee", "last_error": "api.md: duplicate component id", "components": 1}),
		architectureListedSource(map[string]any{"repo": "acme/new", "last_sync_at": nil, "last_commit": nil, "components": 0}),
	)
	x := architectureSourceListExec(page)
	if err := runProjectLeaf(t, x, architectureSourceList, "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) != 1 || names[0] != "list-architecture-source" {
		t.Fatalf("steps = %v, want one list-architecture-source", names)
	}
	if x.Calls[0].In.Path["key"] != "CORE" {
		t.Errorf("path = %v, want key CORE", x.Calls[0].In.Path)
	}
	if want := (url.Values{"limit": {"50"}}); !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	printed := requireOnePrinted(t, x)
	want := strings.Join([]string{
		"Architecture sources of CORE:",
		"- acme/infra@main: commit abc1234, 3 components",
		"- acme/app@release: commit c0ffee, 1 component, last error: api.md: duplicate component id",
		"- acme/new@main: no commit imported, 0 components",
	}, "\n")
	if got := strings.TrimSuffix(printed.Text, "\n"); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
	if printed.Kind != clikit.List || printed.Body == nil || string(printed.Body) != page {
		t.Errorf("printed kind %q body %s, want Dispatch's page byte for byte", printed.Kind, printed.Body)
	}
}

// TestArchitectureSourceListWithNoSource prints today's "CORE has no architecture source."
// (dispatch-command-execute.test.ts, "list of a project that has none sends GET and says so").
func TestArchitectureSourceListWithNoSource(t *testing.T) {
	x := architectureSourceListExec(architectureSourcePage(t, 0, 50, 0))
	if err := runProjectLeaf(t, x, architectureSourceList, "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != "CORE has no architecture source." {
		t.Errorf("text = %q", got)
	}
}

// TestArchitectureSourceListNamesTheNextPage: a page that does not reach the end of the list ends
// with "Next page: offset N.", the line of today's paged search (search-answer.ts).
func TestArchitectureSourceListNamesTheNextPage(t *testing.T) {
	x := architectureSourceListExec(architectureSourcePage(t, 4, 1, 1, architectureListedSource(nil)))
	if err := runProjectLeaf(t, x, architectureSourceList, "--project", "CORE", "--limit", "1", "--offset", "1"); err != nil {
		t.Fatal(err)
	}
	if want := (url.Values{"limit": {"1"}, "offset": {"1"}}); !reflect.DeepEqual(x.Calls[0].In.Query, want) {
		t.Errorf("query = %v, want %v", x.Calls[0].In.Query, want)
	}
	want := "Architecture sources of CORE:\n- acme/infra@main: commit abc1234, 3 components\nNext page: offset 2."
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// TestArchitectureSourceListAllReadsEveryRow: --all reads the whole list as today's
// listArchitectureSources does (whole-list.ts everyRow: pages of 200, each after the first starting
// at the last row before it) and prints {"items", "total"}.
func TestArchitectureSourceListAllReadsEveryRow(t *testing.T) {
	sources := make([]map[string]any, 201)
	for i := range sources {
		sources[i] = architectureListedSource(map[string]any{"repo": fmt.Sprintf("acme/r%03d", i)})
	}
	x := architectureSourceListExec(architectureSourcePage(t, 201, 200, 0, sources[:200]...), architectureSourcePage(t, 201, 200, 199, sources[199:]...))
	if err := runProjectLeaf(t, x, architectureSourceList, "--project", "CORE", "--all"); err != nil {
		t.Fatal(err)
	}
	var queries []url.Values
	for _, call := range x.Calls {
		queries = append(queries, call.In.Query)
	}
	if want := []url.Values{{"limit": {"200"}, "offset": {"0"}}, {"limit": {"200"}, "offset": {"199"}}}; !reflect.DeepEqual(queries, want) {
		t.Fatalf("queries = %v, want %v", queries, want)
	}
	printed := requireOnePrinted(t, x)
	var whole struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(printed.Body, &whole); err != nil || len(whole.Items) != 201 || whole.Total != 201 {
		t.Fatalf("printed body holds %d rows of total %d (%v), want 201", len(whole.Items), whole.Total, err)
	}
	lines := strings.Split(strings.TrimSuffix(printed.Text, "\n"), "\n")
	if len(lines) != 202 || lines[201] != "- acme/r200@main: commit abc1234, 3 components" {
		t.Errorf("text has %d lines, last %q", len(lines), lines[len(lines)-1])
	}
}

// TestArchitectureSourceListRefusesBeforeAnyRequest: project is required, and the page bounds are
// those of the server (1 to 200 rows, offset from 0).
func TestArchitectureSourceListRefusesBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--project", "CORE", "--limit", "0"}, "--limit"},
		{[]string{"--project", "CORE", "--limit", "201"}, "--limit"},
		{[]string{"--project", "CORE", "--offset", "-1"}, "--offset"},
		{[]string{"--project", "CORE", "--all", "--offset", "3"}, "--all"},
	} {
		x := architectureSourceListExec()
		requireProjectUsage(t, x, runProjectLeaf(t, x, architectureSourceList, tc.args...), tc.want)
	}
	x := architectureSourceListExec()
	if err := runProjectLeaf(t, x, architectureSourceList); err == nil || len(x.Calls) != 0 {
		t.Errorf("no --project: error %v after %d steps, want a refusal before any step", err, len(x.Calls))
	}
}
