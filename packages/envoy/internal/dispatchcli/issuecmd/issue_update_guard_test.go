package issuecmd

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestClosedIssueGuardRefusesACloseOfAClosedIssue(t *testing.T) {
	in := dispatchcli.StepInput{Path: map[string]string{"key": "DSP-1"}, Body: issues.StateInput{State: "done", Reason: new(string)}}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("done", map[string]any{"closed_at": "2027-01-01T10:00:00.000Z"})},
	}}
	err := closedIssueGuard(context.Background(), x, in)
	failure := requireFailure(t, err, "ISSUE_CLOSED", "issue is closed; DSP-1 closed at 2027-01-01T10:00:00.000Z, so the close and its reason were not sent")
	if failure.Problem.Status != 409 || failure.Problem.Applied != clikit.AppliedNo {
		t.Fatalf("problem = %+v", failure.Problem)
	}
	requireNames(t, x, "read-issue")
	requireCall(t, x, 0, "read-issue", readQuery, "")

	x = &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"read-issue": {issueRead("in_progress", nil)}}}
	if err := closedIssueGuard(context.Background(), x, in); err != nil {
		t.Fatalf("open issue: %v", err)
	}
	requireNames(t, x, "read-issue")

	x = &cmdtest.Exec{Place: place}
	if err := closedIssueGuard(context.Background(), x, dispatchcli.StepInput{Path: map[string]string{"key": "DSP-1"}, Body: issues.StateInput{State: "todo"}}); err != nil {
		t.Fatalf("status todo: %v", err)
	}
	requireNames(t, x)
}

func TestIssueUpdateMixedCloseOfAClosedIssueWritesNothing(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"read-issue": {issueRead("done", map[string]any{"closed_at": "2027-01-01T10:00:00.000Z"})},
	}}
	err := runLeaf(t, x, "issue", "update", "DSP-1", "--title", "New title", "--status", "done", "--reason", "Shipped")
	requireFailure(t, err, "ISSUE_CLOSED", "issue is closed; DSP-1 closed at 2027-01-01T10:00:00.000Z, so the close and its reason were not sent")
	requireNames(t, x, "read-issue")
}

func TestDuplicateDetailNamesEachCandidate(t *testing.T) {
	candidates := []issues.DuplicateCandidate{
		{Key: "DSP-4", Title: "Port the command", Status: "todo", Href: "/issues/DSP-4"},
		{Key: "OPS-9", Title: "Port the command to Go", Status: "in_progress", Href: "https://dispatch.other/issues/OPS-9"},
	}
	got := duplicateDetail("Port dispatch", candidates, func(path string) string { return linkBase + path })
	want := strings.Join([]string{
		`Not created: "Port dispatch" is a near copy of an open issue.`,
		"DSP-4 [todo] Port the command → https://dispatch.example/issues/DSP-4",
		"OPS-9 [in_progress] Port the command to Go → https://dispatch.other/issues/OPS-9",
		"Read each issue above. If one is the same work, fold this into it by the duplicate rule of skill://using-dispatch.",
		"If none is, run dispatch issue create again with --force, and write in the new issue's spec why it is not each issue named here.",
	}, "\n")
	if got != want {
		t.Fatalf("detail\n%s\nwant\n%s", got, want)
	}
}

func TestUndeclaredNamesEachStepOutsideTheDeclaration(t *testing.T) {
	decl, ok := tools.Lookup("dispatch_issue_update")
	if !ok {
		t.Fatal("dispatch_issue_update has no declaration")
	}
	calls := []cmdtest.Call{
		{Name: "comment-issue", In: dispatchcli.StepInput{Path: map[string]string{"key": "DSP-1"}}},
		{Name: "update-issue", In: dispatchcli.StepInput{Path: map[string]string{"key": "DSP-1"}, Body: issues.UpdateInput{NeedsAdd: &[]string{"DSP-2"}}}},
		{Name: "read-issue", In: dispatchcli.StepInput{Path: map[string]string{"id": "DSP-1"}, Query: url.Values{"ref": {"o/r#1"}, "exclude": {"artifacts"}}}},
		{Name: "set-state", In: dispatchcli.StepInput{Path: map[string]string{"key": "DSP-1"}, Body: issues.StateInput{State: "todo"}}},
	}
	got := undeclared(t, decl, calls)
	want := []string{
		`sent step "comment-issue", which dispatch_issue_update does not declare`,
		`step update-issue of dispatch_issue_update sent body member "needs_add"`,
		`step read-issue of dispatch_issue_update sent query key "ref"`,
		`step read-issue of dispatch_issue_update filled path parameter "id"`,
	}
	if len(got) != len(want) {
		t.Fatalf("problems %q, want %d", got, len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Fatalf("problem %d = %q, want prefix %q", i, got[i], want[i])
		}
	}
}

func TestIssueLeavesBuildAProgram(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("building the program panicked: %v", r)
		}
	}()
	program := dispatchcli.NewProgram(func(string) string { return "" },
		dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, tools.All(), Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"issue", "create"}, {"issue", "update"}, {"issue", "claim"}, {"issue", "release"}} {
		cmd, rest, err := program.Root.Find(path)
		if err != nil || len(rest) != 0 || cmd.CommandPath() != "dispatch "+strings.Join(path, " ") {
			t.Fatalf("dispatch %s: found %v, rest %v, error %v", strings.Join(path, " "), cmd, rest, err)
		}
	}
}
