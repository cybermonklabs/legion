package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type nativeCloseWaitHead struct {
	Task  string    `json:"task"`
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
}

func TestNativeWorkflowCloseWaitInFlight(t *testing.T) {
	const repo, number, task = "acme/widgets", 70, "build"
	rig := newTaskWorkflowRig(t)
	rig.serveTaskPullIdentity(repo, number)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	if rig.github.requests.Load() == 0 {
		t.Fatal("the repository setup did not exercise the GitHub request counter")
	}
	rig.setPlan(t, graphTask(task))
	team, teamRun := activeTaskTeam(t, rig.routeTour)
	teamProject := legionProjectOf(team.issue.Key)
	seedExec(t, rig.database, "hide the executing project from unrelated readers", `update projects set visibility = 'private' where key = $1`, teamProject)
	outsider := outageByItsDaemon(t, rig.routeTour, rig.project(t), nil).As
	wantStatus(t, "the unrelated daemon cannot read the private team", team.call(t, http.MethodGet, "/workflow", outsider, nil), http.StatusNotFound)
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the source task through the executing team", rig.call(t, http.MethodPost,
		"/tasks/"+task+"/take", team.daemon, outsideTaskTakeBody(team.issue.Key, teamRun, rig.revision(t, task), repo, "implementer")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != teamRun {
		t.Fatalf("task take did not save the executing team's attempt: %+v", grant)
	}
	worker := team.worker(t, "session-native-close-wait-worker")
	binding := uuid.NewString()
	wantStatus(t, "confirm the current attempt with a durable report binding",
		rig.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, team.daemon, report.Binding{
			TeamRun: teamRun, Session: worker.Token, BindingID: binding, ReadinessRevision: rig.launchRevision(t, grant.Attempt),
		}), http.StatusOK)

	repositoryID, pullID := testPullIDs(repo, number)
	eventAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	writePull := func(t *testing.T, issue *string, sha, state, title string) {
		t.Helper()
		eventAt = eventAt.Add(time.Second)
		seen := time.Now().UTC()
		head := delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main",
			PullRepositoryID: repositoryID, PullRequestID: pullID, VerifiedHeadRepository: repo,
			IssueKey: issue, AttributionComplete: true, AttributionSource: "title",
			State: state, EventAt: &eventAt, CheckedAt: &seen, Title: title,
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		}
		if issue == nil {
			head.AttributionSource = "none"
		}
		if state == "merged" {
			head.MergeCommitSHA, head.MergedAt = strings.Repeat("c", 40), &eventAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, head); err != nil {
			t.Fatalf("write the provider's %s observation: %v", state, err)
		}
		stored, err := workflowstore.ReadTaskPullHead(t.Context(), rig.database.Pool, repo, number)
		wantIssue := ""
		if issue != nil {
			wantIssue = *issue
		}
		if err != nil || stored.EventAt == nil || !stored.EventAt.Equal(eventAt) || stored.Head != sha || stored.State != state ||
			stored.RepositoryID != repositoryID || stored.PullRequestID != pullID || !stored.AttributionComplete || stored.Issue != wantIssue {
			t.Fatalf("stored observation = %+v, error %v, want %s %s at %s attributed to %q", stored, err, state, sha, eventAt, wantIssue)
		}
	}
	writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "First observation")
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the current worker's exact PR output", rig.submit(t, grant.Attempt, binding, worker, report.Facts{
		Summary: "Prepared the implementation", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
	}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("report did not produce a standing receipt: %+v", receipt)
	}

	read := func(t *testing.T, caller tourCaller, visible, current bool) []nativeCloseWaitHead {
		t.Helper()
		before := rig.github.requests.Load()
		response := wantStatus(t, "read the public source workflow", rig.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		if after := rig.github.requests.Load(); after != before {
			t.Errorf("workflow made %d GitHub requests", after-before)
		}
		view := decodeBody[issueWorkflowSnapshot](t, response)
		if view.TaskWorkflow == nil || view.Issue != rig.issue.Key || !view.Open {
			t.Fatalf("source workflow must stay open: %s", response.Body)
		}
		attempt := taskAttemptIn(t, *view.TaskWorkflow, grant.Attempt)
		if attempt.Current != current || attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != taskWorkflowHead ||
			(current && taskSlotIn(t, *view.TaskWorkflow, task).Attempt != grant.Attempt) {
			t.Fatalf("the read lost the original saved attempt or result: %+v", attempt)
		}
		if visible {
			if attempt.TeamIssue != team.issue.Key || attempt.TeamProject != teamProject || attempt.TeamRun != teamRun {
				t.Fatalf("authorized workflow omitted the executing team: %+v", attempt)
			}
		} else if attempt.TeamIssue != "" || attempt.TeamProject != "" || attempt.TeamRun != "" || attempt.Step != nil ||
			strings.Contains(response.Body.String(), team.issue.Key) || strings.Contains(response.Body.String(), teamRun) {
			t.Fatalf("the public workflow exposed the private team's identity or step: %s", response.Body)
		}
		return decodeBody[struct {
			CloseWait struct {
				InFlight []nativeCloseWaitHead `json:"inFlight"`
			} `json:"closeWait"`
		}](t, response).CloseWait.InFlight
	}
	assertHold := func(t *testing.T, caller tourCaller) time.Time {
		t.Helper()
		heads := read(t, caller, true, true)
		if len(heads) != 1 || heads[0].Task != task || heads[0].Head != taskWorkflowHead || heads[0].Since.IsZero() {
			t.Errorf("workflow closeWait.inFlight = %+v, want task %s and exact open head %s with a recorded since", heads, task, taskWorkflowHead)
			return time.Time{}
		}
		return heads[0].Since
	}
	assertAbsent := func(t *testing.T, caller tourCaller, visible, current bool) {
		t.Helper()
		if holds := read(t, caller, visible, current); len(holds) != 0 {
			t.Errorf("workflow disclosed an in-flight hold without current visible evidence: %+v", holds)
		}
	}

	countWakes := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
			where issue_key = $1 and type = $2 and payload->>'repository' = $3 and (payload->>'number')::int = $4`,
			rig.issue.Key, report.TaskGitHubReadinessChangedEvent, repo, number).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	first := assertHold(t, rig.daemon)
	t.Run("team visibility", func(t *testing.T) {
		if since := assertHold(t, team.daemon); !since.Equal(first) {
			t.Errorf("the owning and executing daemons see different starts: %s and %s", first, since)
		}
		assertAbsent(t, outsider, false, true)
	})
	t.Run("ordinary metadata refresh retains the start", func(t *testing.T) {
		wakes := countWakes(t)
		writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "Edited title, same head and attribution")
		if since := assertHold(t, rig.daemon); !since.Equal(first) {
			t.Errorf("same-head metadata refresh changed since from %s to %s", first, since)
		}
		if after := countWakes(t); after != wakes {
			t.Errorf("same-head metadata refresh recorded %d new workflow wakes, want 0", after-wakes)
		}
	})
	t.Run("closed and reopened at the same head", func(t *testing.T) {
		writePull(t, &rig.issue.Key, taskWorkflowHead, "closed", "Closed without merging")
		assertAbsent(t, rig.daemon, true, true)
		writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "Reopened at the same commit")
		if since := assertHold(t, rig.daemon); !since.IsZero() && !since.After(first) {
			t.Errorf("reopened head retained the previous hold's start %s", first)
		}
	})
	t.Run("stale head, unbound pull, and foreign attribution", func(t *testing.T) {
		wakes := countWakes(t)
		writePull(t, &rig.issue.Key, strings.Repeat("e", 40), "open", "New commit on the original pull")
		assertAbsent(t, rig.daemon, true, true)
		if after := countWakes(t); after != wakes+1 {
			t.Errorf("moving the held head recorded %d new workflow wakes, want 1", after-wakes)
		}
		writePull(t, nil, taskWorkflowHead, "open", "Attribution removed")
		assertAbsent(t, rig.daemon, true, true)
		writePull(t, &team.issue.Key, taskWorkflowHead, "open", "Now attributed to another issue")
		assertAbsent(t, rig.daemon, true, true)
		writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "Correct source attribution restored")
		assertHold(t, rig.daemon)
		originalPullID := pullID
		pullID++
		writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "Same spelling, different immutable pull request")
		assertAbsent(t, rig.daemon, true, true)
		assertAbsent(t, team.daemon, true, true)
		pullID = originalPullID
		writePull(t, &rig.issue.Key, taskWorkflowHead, "open", "Original immutable pull request")
		assertHold(t, rig.daemon)
	})
	t.Run("same issue changes its executing team", func(t *testing.T) {
		previous, priorTeam := grant.Attempt, team
		seedExec(t, rig.database, "remove the superseded attempt from the selected result", `update workflow_task_slots
			set attempt = null, result_attempt = null, closed_at = null where issue_key = $1 and attempt = $2`, rig.issue.Key, previous)
		assertAbsent(t, rig.daemon, true, false)
		assertAbsent(t, priorTeam.daemon, true, false)

		team, teamRun = activeTaskTeam(t, rig.routeTour)
		teamProject = legionProjectOf(team.issue.Key)
		seedExec(t, rig.database, "keep the new executing team private", `update projects set visibility = 'private' where key = $1`, teamProject)
		grant = decodeBody[report.TaskGrant](t, wantStatus(t, "the replacement team takes the same source task", rig.call(t, http.MethodPost,
			"/tasks/"+task+"/take", team.daemon, outsideTaskTakeBody(team.issue.Key, teamRun, rig.revision(t, task), repo, "implementer")), http.StatusOK))
		if grant.Attempt == "" || grant.Attempt == previous || grant.TeamRun != teamRun {
			t.Fatalf("the replacement team did not receive fresh custody: %+v", grant)
		}
		worker, binding = team.worker(t, "session-native-close-wait-replacement"), uuid.NewString()
		wantStatus(t, "confirm the replacement team's launch with a durable report binding",
			rig.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, team.daemon, report.Binding{
				TeamRun: teamRun, Session: worker.Token, BindingID: binding, ReadinessRevision: rig.launchRevision(t, grant.Attempt),
			}), http.StatusOK)
		receipt = decodeBody[report.Receipt](t, wantStatus(t, "accept the replacement worker's exact output", rig.submit(t, grant.Attempt, binding, worker, report.Facts{
			Summary: "Prepared the replacement implementation", Commit: taskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
		}), http.StatusOK))
		if receipt.ID == "" || receipt.Status != report.Accepted {
			t.Fatalf("the replacement report did not produce a standing receipt: %+v", receipt)
		}
		want := assertHold(t, rig.daemon)
		if since := assertHold(t, team.daemon); !since.Equal(want) {
			t.Errorf("source and replacement daemons see different starts: %s and %s", want, since)
		}
		assertAbsent(t, priorTeam.daemon, false, true)
		assertAbsent(t, outsider, false, true)
	})
	t.Run("merged pull", func(t *testing.T) {
		writePull(t, &rig.issue.Key, taskWorkflowHead, "merged", "Merged the original pull")
		assertAbsent(t, rig.daemon, true, true)
		view := readDependencyWorkflow(t, rig)
		if !slices.ContainsFunc(view.PullRequests, func(p workflowstore.TaskPull) bool {
			return p.Repository == repo && p.Number == number && p.State == "merged" && p.Head == taskWorkflowHead
		}) {
			t.Fatalf("the existing finalized pull evidence disappeared: %+v", view.PullRequests)
		}
	})
}
