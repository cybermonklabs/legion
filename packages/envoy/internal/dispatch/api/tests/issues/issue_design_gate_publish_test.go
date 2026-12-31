//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []core.IssueDesignGateForTest) issues.IssueDesignGatesForTest {
	t.Helper()
	response := apitest.PublishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": apitest.SessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.IssueDesignGatesForTest](t, response)
}

func TestTwoDesignGatePublishesOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateAdviceProject(t, handler, "DGATE")
	issue := testserver.CreateAdviceIssue(t, handler, "DGATE", "Racing publishes", nil).Key
	sets := [][]core.IssueDesignGateForTest{
		{{Step: model.GatedStepCriteria, ArtifactID: "artifact-a"}},
		{{Step: model.GatedStepSpec, ArtifactID: "artifact-b"}},
	}
	for round := range 20 {
		publishDesignGates(t, handler, issue, []core.IssueDesignGateForTest{
			{Step: model.GatedStepCriteria, ArtifactID: "artifact-z"},
			{Step: model.GatedStepSpec, ArtifactID: "artifact-z"},
		})
		codes := make([]int, 2)
		answers := make([][]core.IssueDesignGateForTest, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := apitest.PublishDesignGatesResponse(t, handler, issue, map[string]any{"gates": set, "actor": apitest.SessionActor()})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = apitest.DecodeBody[issues.IssueDesignGatesForTest](t, response).Gates
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := testserver.RecordedDesignGates(t, handler, issue)
		if !slices.Equal(stored, sets[0]) && !slices.Equal(stored, sets[1]) {
			t.Errorf("round %d: the issue records %v, want exactly %v or %v", round+1, stored, sets[0], sets[1])
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("round %d: publish %d answered %d, want 200", round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("round %d: publish %d of %v answered %v, want the set it stored", round+1, index, set, answers[index])
			}
		}
	}
}

func TestADesignGateRowOfTheDecisionsStepIsIgnored(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{AdviceBound: testwait.UntilGiveUp(t)}})
	ctx := context.Background()
	apitest.CreateAdviceProject(t, handler, "DROW")
	if _, err := database.Pool.Exec(ctx, `update projects set gated_steps = array['decisions'] where key = 'DROW'`); err != nil {
		t.Fatalf("store the project's list as the release before published it: %v", err)
	}
	spec := "# Design\n\nThe design, as approved.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "DROW", "Gated before the release", &spec)
	publishDesignGates(t, handler, issue.Key, []core.IssueDesignGateForTest{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}})
	if _, err := database.Pool.Exec(ctx, `insert into design_gates (issue, step, artifact_id) values ($1, 'decisions', $2)`,
		issue.Key, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("store a row of the decisions step as the release before wrote it: %v", err)
	}
	decisionsRows := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from design_gates where issue = $1 and step = 'decisions'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count the decisions rows: %v", err)
		}
		return count
	}

	specOnly := []core.IssueDesignGateForTest{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
	if got := testserver.RecordedDesignGates(t, handler, issue.Key); !slices.Equal(got, specOnly) {
		t.Fatalf("%s records %#v beside a row of the decisions step, want the spec's row alone %#v", issue.Key, got, specOnly)
	}
	approved := apitest.ApproveAdviceDocument(t, handler, issue.PrimaryArtifactID)
	superseded := testserver.SupersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
	if want := []displaymodel.SupersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}; !slices.Equal(superseded.DesignGates, want) {
		t.Fatalf("the superseded-approval advice names %#v, want %#v: the spec step alone, on a list of the decisions step alone read as [spec]",
			superseded.DesignGates, want)
	}
	if rows := decisionsRows(); rows != 1 {
		t.Fatalf("%s holds %d rows of the decisions step after the reads, want the one stored: no read deletes it", issue.Key, rows)
	}
	projects := apitest.DecodeBody[[]model.Project](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice"))
	for _, project := range projects {
		if project.Key == "DROW" && !slices.Equal(project.GatedSteps, []string{model.GatedStepSpec}) {
			t.Fatalf("the project list reads DROW's stored [decisions] as %v, want [spec]", project.GatedSteps)
		}
	}

	published := publishDesignGates(t, handler, issue.Key, []core.IssueDesignGateForTest{
		{Step: "decisions", ArtifactID: issue.PrimaryArtifactID},
		{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
	})
	if !slices.Equal(published.Gates, specOnly) || decisionsRows() != 0 {
		t.Fatalf("a publish holding the decisions step answered %#v and left %d rows of it, want %#v and none",
			published.Gates, decisionsRows(), specOnly)
	}
}
