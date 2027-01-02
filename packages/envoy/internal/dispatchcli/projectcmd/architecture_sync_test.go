package projectcmd

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func architectureSyncedSource(overrides map[string]any) map[string]any {
	source := map[string]any{
		"project": "CORE", "repo": "legion/arch", "branch": "main", "enabled": true,
		"created_by": map[string]any{"kind": "user", "id": "alice"}, "created_at": "2026-09-17T00:00:00Z",
		"last_sync_at": "2026-09-17T00:05:00Z", "last_commit": "c0ffee", "last_error": nil, "components": 4,
	}
	for k, v := range overrides {
		source[k] = v
	}
	return source
}

func architectureSyncExec(t *testing.T, sources ...map[string]any) (*cmdtest.Exec, []byte) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"items": sources, "total": len(sources), "limit": len(sources), "offset": 0})
	if err != nil {
		t.Fatal(err)
	}
	return &cmdtest.Exec{Place: projectTestOrigin, Replies: map[string][]cmdtest.Reply{
		"sync-architecture-source": {{Status: 200, Body: body}},
	}}, body
}

// TestArchitectureSyncRepoImportsOnlyThatSource follows today's dispatch_architecture_sync
// (dispatch-execute.test.ts, "dispatch_architecture_sync --repo imports only that source"): the
// body is {"repos":[REPO]} and one source synced prints one line.
func TestArchitectureSyncRepoImportsOnlyThatSource(t *testing.T) {
	x, body := architectureSyncExec(t, architectureSyncedSource(map[string]any{"repo": "acme/infra", "last_commit": "beef01"}))
	if err := runProjectLeaf(t, x, architectureSync, "--project", "CORE", "--repo", "acme/infra"); err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) != 1 || names[0] != "sync-architecture-source" {
		t.Fatalf("steps = %v, want one sync-architecture-source", names)
	}
	if x.Calls[0].In.Path["key"] != "CORE" {
		t.Errorf("path = %v, want key CORE", x.Calls[0].In.Path)
	}
	sent, err := json.Marshal(x.Calls[0].In.Body)
	if err != nil || string(sent) != `{"repos":["acme/infra"]}` {
		t.Errorf("body = %s (%v), want {\"repos\":[\"acme/infra\"]}", sent, err)
	}
	printed := requireOnePrinted(t, x)
	want := "Synced CORE architecture from acme/infra@main: commit beef01 (2026-09-17T00:05:00Z)."
	if got := strings.TrimSuffix(printed.Text, "\n"); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if printed.Kind != clikit.List || string(printed.Body) != string(body) {
		t.Errorf("printed kind %q body %s, want Dispatch's page byte for byte", printed.Kind, printed.Body)
	}
}

// TestArchitectureSyncWithNoRepoSendsNoBody: today's sync of every source posts no body
// (dispatch-execute.test.ts, "dispatch_architecture_sync imports every source and answers one line
// per source": the request is the route alone). A null commit and a null sync time print unknown
// and unknown time (projects.ts architectureSyncLines).
func TestArchitectureSyncWithNoRepoSendsNoBody(t *testing.T) {
	x, _ := architectureSyncExec(t, architectureSyncedSource(map[string]any{"last_commit": nil, "last_sync_at": nil}))
	if err := runProjectLeaf(t, x, architectureSync, "--project", "CORE"); err != nil {
		t.Fatal(err)
	}
	if x.Calls[0].In.Body != nil {
		t.Errorf("body = %#v, want none", x.Calls[0].In.Body)
	}
	want := "Synced CORE architecture from legion/arch@main: commit unknown (unknown time)."
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// TestArchitectureSyncFailsWhenASourceFailed: today's sync marks the result refused, exit 1,
// when any source has a last_error, and gives one or two lines per source (dispatch-execute.test.ts,
// "dispatch_architecture_sync imports every source and answers one line per source"). The Go
// dispatch prints nothing on stdout for a failure and gives the lines in one problem on stderr; the
// sync landed, so the problem says applied yes.
func TestArchitectureSyncFailsWhenASourceFailed(t *testing.T) {
	x, _ := architectureSyncExec(t,
		architectureSyncedSource(nil),
		architectureSyncedSource(map[string]any{
			"repo": "acme/infra", "branch": "release", "last_sync_at": "2026-09-17T00:06:00Z", "last_commit": "beef01",
			"last_error": `component id "api" is already a component of CORE from legion/arch`,
		}),
		architectureSyncedSource(map[string]any{
			"repo": "acme/tools", "last_sync_at": "2026-09-17T00:07:00Z", "last_commit": nil,
			"last_error": "tools.md: missing title", "components": 0,
		}),
		architectureSyncedSource(map[string]any{
			"repo": "acme/docs", "branch": "next", "last_sync_at": "2026-09-17T00:08:00Z", "last_commit": nil,
			"last_error": `component id "api" is already a component of CORE from legion/arch`, "components": 1,
		}),
	)
	err := runProjectLeaf(t, x, architectureSync, "--project", "CORE")
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != clikit.Failed {
		t.Fatalf("error = %v, want a failure with exit 1", err)
	}
	if len(x.Printed) != 0 {
		t.Errorf("a failure printed %d results on stdout", len(x.Printed))
	}
	want := []string{
		"Synced CORE architecture from legion/arch@main: commit c0ffee (2026-09-17T00:05:00Z).",
		`Sync failed for CORE (acme/infra@release): component id "api" is already a component of CORE from legion/arch`,
		"The previous model of acme/infra stays up (commit beef01).",
		"Sync failed for CORE (acme/tools@main): tools.md: missing title",
		"No model has ever imported from acme/tools.",
		`Sync failed for CORE (acme/docs@next): component id "api" is already a component of CORE from legion/arch`,
		"The previous model of acme/docs stays up (1 component).",
	}
	if !reflect.DeepEqual(failure.Problem.Problems, want) {
		t.Errorf("problems =\n%q\nwant\n%q", failure.Problem.Problems, want)
	}
	if failure.Problem.Applied != clikit.AppliedYes || failure.Problem.Detail == "" || failure.Problem.Code == "" {
		t.Errorf("problem = %+v, want a code, a detail and applied yes", failure.Problem)
	}
}

// TestArchitectureSyncRefusesABadRepoBeforeAnyRequest: dispatch_architecture_sync refuses a repo
// that is not owner/name (shared.ts SOURCE_REPO_PATTERN) with "repo is not a repository: give it as
// owner/name, such as acme/infra.", here under its flag's name.
func TestArchitectureSyncRefusesABadRepoBeforeAnyRequest(t *testing.T) {
	for _, repo := range []string{"acme", "acme/..", "acme/.", "acme/infra/extra", "ac me/infra"} {
		x, _ := architectureSyncExec(t)
		requireProjectUsage(t, x, runProjectLeaf(t, x, architectureSync, "--project", "CORE", "--repo", repo),
			"--repo is not a repository: give it as owner/name, such as acme/infra.")
	}
}

// TestArchitectureSyncNeedsAProject: project is a required argument of
// dispatch_architecture_sync.
func TestArchitectureSyncNeedsAProject(t *testing.T) {
	x, _ := architectureSyncExec(t)
	if err := runProjectLeaf(t, x, architectureSync); err == nil || len(x.Calls) != 0 {
		t.Errorf("error %v after %d steps, want a refusal before any step", err, len(x.Calls))
	}
}

// TestArchitectureSyncDryRunPrintsTheArguments: a dry run sends nothing and prints the parsed
// arguments as JSON, as today's dispatch does.
func TestArchitectureSyncDryRunPrintsTheArguments(t *testing.T) {
	x, _ := architectureSyncExec(t)
	x.Dry = true
	if err := runProjectLeaf(t, x, architectureSync, "--project", "CORE", "--repo", "acme/infra"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 0 {
		t.Fatalf("a dry run sent %v", x.Names())
	}
	want := "{\n  \"project\": \"CORE\",\n  \"repo\": \"acme/infra\"\n}"
	if got := strings.TrimSuffix(requireOnePrinted(t, x).Text, "\n"); got != want {
		t.Errorf("dry run printed %q, want %q", got, want)
	}
}
