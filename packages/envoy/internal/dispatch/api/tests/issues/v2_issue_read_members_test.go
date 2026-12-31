//go:build testhooks

package issues_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func TestEachIssueReadsApprovalGateMasksAPrivateProjectsReviewerAsItsArtifactsDo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := rig.Issue(t, apitest.BrokerTestProject, "A spec that a private project's session reviewed", map[string]any{"spec": "# Spec\n\nOne.\n"})
	private := apitest.PrivateTestProject
	reviewer := model.Actor{Kind: "session", ID: "a-session-of-the-private-project", Project: &private, Proven: true}
	const reason = "Name the **rollback** path."
	apitest.SeedExec(t, rig.Database, "a review by the private project's session", `
		insert into artifact_reviews (artifact_id, version, state, actor, reason)
		select id, 1, 'changes_requested', $2::jsonb, $3 from artifacts where issue_key = $1 and is_primary
	`, key, reviewer, reason)
	rig.MakePrivate(t)

	v1 := "/api/v1/issues/" + key
	for _, read := range []struct{ name, target string }{
		{"the v1 read", v1},
		{"the v1 read at a cut", testserver.WithAsOf(t, v1, apitest.DatabaseCut(t, rig.Database))},
		{"the v2 read", "/api/v2/issues/" + key + "?include=approval_gate"},
	} {
		for _, reader := range []struct {
			name    string
			request *http.Request
			want    model.Actor
		}{
			{"a reader of the private project", apitest.NewDispatchRequest(t, http.MethodGet, read.target, nil, apitest.BrokerTestPerson), reviewer},
			{"a reader without the private project", rig.Caller.Presenting(t, http.MethodGet, read.target, apitest.ScopedToken, nil),
				model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}},
		} {
			t.Run(read.name+", "+reader.name, func(t *testing.T) {
				reader.request.Header.Set(texttrees.Header, "1")
				response := rig.Serve(reader.request)
				apitest.RequireTaken(t, "read the issue with its approval gate", response, http.StatusOK)
				answer := apitest.DecodeBody[struct {
					Artifacts []struct {
						ID       string                                 `json:"id"`
						Approval *displaymodel.ArtifactApprovalWithTree `json:"approval"`
					} `json:"artifacts"`
					Gate []displaymodel.ApprovalGateLine `json:"approval_gate"`
				}](t, response)
				if len(answer.Gate) != 1 || answer.Gate[0].ArtifactID == nil || answer.Gate[0].Approval == nil || len(answer.Artifacts) != 1 {
					t.Fatalf("the read answers %s, want one document and one gate line with its approval", response.Body.String())
				}
				line := answer.Gate[0]
				if line.Approval.By == nil || !reflect.DeepEqual(*line.Approval.By, reader.want) {
					t.Errorf("the gate line's reviewer = %+v, want %+v", line.Approval.By, reader.want)
				}
				if line.Approval.Reason == nil || *line.Approval.Reason != reason || len(line.Approval.ReasonTree) == 0 {
					t.Errorf("the gate line's reason = %+v, want %q and its tree", line.Approval, reason)
				}
				if *line.ArtifactID != answer.Artifacts[0].ID || !reflect.DeepEqual(line.Approval, answer.Artifacts[0].Approval) {
					t.Errorf("the gate line %+v differs from the document's approval %+v", line.Approval, answer.Artifacts[0].Approval)
				}
				if seen := strings.Contains(response.Body.String(), reviewer.ID); seen != (reader.want.ID == reviewer.ID) {
					t.Errorf("the read names the private project's session: %t; body %s", seen, response.Body.String())
				}
			})
		}
	}
}

func TestTheV2IssueReadsIncludedMembersStayWithTheReadersOfAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := rig.Issue(t, apitest.PrivateTestProject, "Private work with a pull request", map[string]any{"spec": "# Spec\n\nOne.\n"})
	at := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{
		Repo: "acme/private-work", Number: 41, State: "open", Issue: key, Url: "https://github.com/acme/private-work/pull/41", EventAt: &at,
	})
	rig.MakePrivate(t)

	const query = "?include=pull_request,approval_gate,conversation_nodes"
	for _, row := range []struct {
		query string
		want  bool
	}{{"", false}, {query, true}} {
		inside := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+key+row.query, nil)
		apitest.RequireTaken(t, "read the private issue as its project's owner", inside, http.StatusOK)
		read := apitest.DecodeBody[map[string]any](t, inside)
		for _, member := range []string{"pull_request", "approval_gate", "conversation_nodes"} {
			if _, held := read[member]; held != row.want {
				t.Errorf("the owner's read with the query %q carries %s: %t, want %t; body %s", row.query, member, held, row.want, inside.Body.String())
			}
		}
	}

	outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+key+query, nil)
	missing := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+apitest.MissingIssue+query, nil)
	want := strings.ReplaceAll(missing.Body.String(), apitest.MissingIssue, key)
	if outside.Code != http.StatusNotFound || missing.Code != http.StatusNotFound || outside.Body.String() != want {
		t.Errorf("a reader without the project gets %d %s, want the 404 of an issue that does not exist, %s",
			outside.Code, outside.Body.String(), want)
	}
}
