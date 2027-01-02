package docref

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const testID = "78cd6000-0a85-4eed-aa76-f51ffba7fbd8"

func TestParseReference(t *testing.T) {
	for _, tc := range []struct {
		ref, kind, issue, project, session, external string
		version                                      int
	}{
		{"DSP-1", Issue, "DSP-1", "", "", "", 0},
		{"dispatch://DSP-1/spec", Spec, "DSP-1", "", "", "", 0},
		{"DSP-1/spec@v3", Spec, "DSP-1", "", "", "", 3},
		{"DSP-1/artifact/spec@v3", Spec, "DSP-1", "", "", "", 3},
		{"DSP-1/plan@v2", Plan, "DSP-1", "", "", "", 2},
		{"https://dispatch.example/issues/DSP-1/artifacts/notes-md?v=3", Artifact, "DSP-1", "", "", "", 3},
		{"https://dispatch.example/issues/DSP-1/spec#top", Spec, "DSP-1", "", "", "", 0},
		{"https://dispatch.example/projects/OPS/documents/notes-md?version=3", Artifact, "", "OPS", "", "", 3},
		{"OPS/artifact/notes", Artifact, "", "OPS", "", "", 0},
		{"DSP/artifact/Notes%20and%20logs@v3", Artifact, "", "DSP", "", "", 3},
		{"dispatch://agent/S/artifact/notes@v1", AgentFile, "", "", "S", "", 1},
		{"dispatch://agent/no%20session/artifact/notes", AgentFile, "", "", "no%20session", "", 0},
		{"theorem-labs/infra#17", Issue, "", "", "", "theorem-labs/infra#17", 0},
		{testID + "@v4", Artifact, "", "", "", "", 4},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			got, err := Parse(tc.ref)
			if err != nil || got.Kind != tc.kind || got.Issue != tc.issue || got.Project != tc.project || got.Session != tc.session || got.External != tc.external {
				t.Fatalf("Parse = %+v, %v, want %+v", got, err, tc)
			}
			if tc.version == 0 {
				if got.Version != nil {
					t.Fatalf("Parse supplied a version for %q", tc.ref)
				}
			} else if got.Version == nil || *got.Version != tc.version {
				t.Fatalf("Parse did not select version %d for %q", tc.version, tc.ref)
			}
		})
	}
	for _, ref := range []string{"dsp-1", "dispatch://dsp-1/spec", "DSP-1/ask/123", "DSP-1/artifact/notes@v0", "DSP-1/artifact/notes@v01", "DSP-1/artifact/notes@v+1", "DSP-1/artifact/notes%2Dmd", "DSP-1/artifact/a%2fb", "dispatch://agent/no session/artifact/notes", "https://dispatch.example/agents/no%C2%A0session/artifacts/notes", "https://dispatch.example/issues/DSP-1/artifacts/notes-md?v=01", "https://dispatch.example/issues/DSP-1/spec#b-ship-it"} {
		t.Run(ref, func(t *testing.T) {
			x := &cmdtest.Exec{}
			_, err := Resolve(t.Context(), x, ref, "")
			var problem *clikit.CommandError
			if !errors.As(err, &problem) || problem.Exit != clikit.BadUsage || len(x.Calls) != 0 {
				t.Fatalf("%q gives %v, calls %+v, want usage before a request", ref, err, x.Calls)
			}
		})
	}
}

func TestResolveProjectDocumentFromFallbackPage(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-project-artifact": {{Err: clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_FOUND"})}},
		"list-project-artifact": {
			{Body: []byte(`{"items":[],"total":0}`)},
			{Body: []byte(`{"items":[{"id":"` + testID + `","project":"DSP","name":"Notes.txt","slug":"notes-txt"}],"total":1}`)},
		},
	}}
	got, err := Resolve(t.Context(), x, "DSP/artifact/Notes.txt@v2", "")
	if err != nil || got.ID != testID || got.Project != "DSP" || got.Slug != "notes-txt" || got.Version == nil || *got.Version != 2 {
		t.Fatalf("resolved %+v, %v, want the ID and version of Notes.txt", got, err)
	}
	if len(x.Calls) != 3 || x.Calls[0].In.Path["slug"] != "Notes.txt" || x.Calls[1].In.Query.Get("reference") != "Notes.txt" || x.Calls[2].In.Query.Has("reference") || x.Calls[2].In.Query.Get("limit") != "200" || x.Calls[2].In.Query.Get("issue") != "none" {
		t.Fatalf("calls = %+v, want one project read, one reference query and one bounded project list", x.Calls)
	}
}

func TestResolveProjectDocumentAcceptsHTTPNotFoundForFallback(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		status     int
		sent       bool
		fallsBack  bool
	}{
		{"artifact not found", "ARTIFACT_NOT_FOUND", http.StatusNotFound, true, true},
		{"legacy response without a code", "HTTP_ERROR", http.StatusNotFound, true, true},
		{"server lacks route", "SERVER_LACKS_OPERATION", http.StatusNotFound, false, false},
		{"forbidden", "FORBIDDEN", http.StatusForbidden, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{
				Status: tc.status, Code: tc.code, Detail: tc.name,
			}, Sent: tc.sent}
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
				"read-project-artifact": {{Err: refusal}},
				"list-project-artifact": {{Body: []byte(`{"items":[{"id":"` + testID + `","project":"DSP","name":"Notes.txt","slug":"notes-txt"}],"total":1}`)}},
			}}
			got, err := Resolve(t.Context(), x, "DSP/artifact/Notes.txt", "")
			if !tc.fallsBack {
				if !errors.Is(err, refusal) || len(x.Calls) != 1 {
					t.Fatalf("resolved %+v, %v, calls %+v, want the original refusal", got, err, x.Calls)
				}
				return
			}
			if err != nil || got.ID != testID || len(x.Calls) != 2 || x.Calls[1].In.Query.Get("issue") != "none" || x.Calls[1].In.Query.Get("reference") != "Notes.txt" {
				t.Fatalf("resolved %+v, %v, calls %+v, want a v2 lookup after the v1 refusal", got, err, x.Calls)
			}
		})
	}
}

func TestResolveDeletedArtifactIncludesDeletionAttribution(t *testing.T) {
	const deletedAt = "2026-10-01T08:00:00Z"
	const record = `{"id":"` + testID + `","project":"DSP","name":"Notes.txt","slug":"notes-txt","deleted_at":"` + deletedAt + `","deleted_by":{"kind":"session","id":"worker","origin":{"session_title":"Release builder"}}}`
	ref, err := Parse("DSP/artifact/notes-txt")
	if err != nil {
		t.Fatal(err)
	}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-project-artifact": {{Err: clikit.Failure(clikit.Problem{Status: http.StatusGone, Code: "ARTIFACT_DELETED"})}},
		"list-project-artifact": {
			{Body: []byte(`{"items":[],"total":0}`)},
			{Body: []byte(`{"items":[` + record + `],"total":1}`)},
		},
	}}
	got, err := ResolveRef(t.Context(), x, ref, "", Steps{}, Options{Deleted: true})
	if err != nil || got.ID != testID || !got.Deleted || len(x.Calls) != 3 || x.Calls[2].In.Query.Get("include_deleted") != "true" {
		t.Fatalf("resolved %+v, %v, calls %+v, want the row from the deleted listing", got, err, x.Calls)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var attribution struct {
		DeletedAt *time.Time
		DeletedBy *struct {
			Kind, ID string
			Origin   struct {
				SessionTitle string `json:"session_title"`
			}
		}
	}
	if err := json.Unmarshal(data, &attribution); err != nil {
		t.Fatal(err)
	}
	if attribution.DeletedAt == nil || attribution.DeletedAt.Format(time.RFC3339) != deletedAt ||
		attribution.DeletedBy == nil || attribution.DeletedBy.Kind != "session" || attribution.DeletedBy.ID != "worker" || attribution.DeletedBy.Origin.SessionTitle != "Release builder" {
		t.Fatalf("resolved %s, want the recorded deletion time and actor", data)
	}
}

func TestResolveRefusesAnArtifactIDOutsideItsOwner(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-artifact": {{Body: []byte(`{"id":"` + testID + `","project":"DSP","issue_key":"DSP-2","slug":"spec"}`)}},
	}}
	got, err := Resolve(t.Context(), x, "DSP-1/artifact/"+testID, "")
	if err == nil || !strings.Contains(err.Error(), "No artifact matches") || got.ID != "" || len(x.Calls) != 1 {
		t.Fatalf("resolved %+v, %v, calls %+v, want one read and a refusal", got, err, x.Calls)
	}
}

func TestResolveIssueAsksForTwoIssuesOfTheReferenceAtTheCut(t *testing.T) {
	const cut = "2026-10-01T08:00:00Z"
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"resolve-issue": {{Body: []byte(`{"items":[{"key":"DSP-7"}],"total":1}`)}},
	}}
	got, err := ResolveIssue(t.Context(), x, Ref{Kind: Issue, External: "sjawhar/legion#12"}, cut, "")
	if err != nil || got != "DSP-7" {
		t.Fatalf("resolved %q, %v, want DSP-7", got, err)
	}
	if len(x.Calls) != 1 || x.Calls[0].Name != "resolve-issue" || x.Calls[0].In.Query.Encode() != "as_of=2026-10-01T08%3A00%3A00Z&limit=2&ref=sjawhar%2Flegion%2312" {
		t.Fatalf("calls = %+v, want one resolve-issue query with the reference, the cut and a limit of 2", x.Calls)
	}
}

func TestResolvePlanUsesItsIssuePointerAtCut(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-plan-owner": {{Body: []byte(`{"plan_artifact_id":"` + testID + `"}`)}},
		"read-artifact":   {{Body: []byte(`{"id":"` + testID + `","issue_key":"DSP-1","slug":"renamed-plan","role":"plan"}`)}},
	}}
	ref, err := Parse("DSP-1/plan@v2")
	if err != nil {
		t.Fatal(err)
	}
	const cut = "2026-10-01T08:00:00Z"
	got, err := ResolveRef(t.Context(), x, ref, cut, Steps{Issue: "read-plan-owner"})
	if err != nil || got.ID != testID || got.Role != "plan" || got.Slug != "renamed-plan" || got.Version == nil || *got.Version != 2 {
		t.Fatalf("resolved %+v, %v, want the plan pointed to by the issue", got, err)
	}
	if len(x.Calls) != 2 || x.Calls[0].Name != "read-plan-owner" || x.Calls[0].In.Query.Get("as_of") != cut || x.Calls[1].In.Query.Get("as_of") != cut {
		t.Fatalf("calls = %+v, want both reads at the cut", x.Calls)
	}
}
