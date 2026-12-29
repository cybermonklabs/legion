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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestGeneratedProductionChecksTheVerifiedProtectedDelivery drives a generated production check
// through its real routes, from take and launch confirmation through report and standing to the
// verified close. The check's one subject is the verified protected delivery of its input's pull
// request (workflowstore.TaskWorkflow.ProductionMerge): the pull request's own protected merge, or
// the merge of the pull request it merged through when that one delivers it. An intermediate merge
// is refused at launch and at report, and an input whose delivery is not yet proven holds the close
// with no check to run.
func TestGeneratedProductionChecksTheVerifiedProtectedDelivery(t *testing.T) {
	const joiner = settlementPull + 100
	own, intermediate, joined := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name                  string
		joins, joinerMerged   bool
		subject, refusedMerge string
		offDefault, renamed   bool
	}{
		{name: "a direct delivery checks its own protected merge", subject: own},
		{name: "the original repository was renamed", subject: own, renamed: true},
		{name: "a merged-through input checks the joiner's delivered merge", joins: true, joinerMerged: true, subject: joined},
		{name: "an intermediate merge is refused", joins: true, joinerMerged: true, subject: joined, refusedMerge: intermediate},
		{name: "an unproven delivery holds the close", joins: true},
		{name: "a merge outside the recorded default branch holds the close", offDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
			rig.holdSettlementRepository(t)
			const projectRole = "tester"
			decodeBody[model.PlanRecord](t, wantStatus(t, "register the plan with production verification",
				f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
					"source": "default", "generation": 1, "production_check_role": projectRole,
					"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
				}), http.StatusOK))
			if _, err := f.database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			writeHead(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, settlementRepo, settlementPull); err != nil {
				t.Fatal(err)
			}
			implementer := f.worker(t, "session-production-input")
			input := f.take(t, "input", f.team)
			f.reportFor(t, input, f.confirm(t, input, f.team, implementer), implementer, report.Facts{
				Summary: "Work published", Body: "{}", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
			})

			// GitHub's facts: the input lands on main, at its own merge or at a commit that is the
			// head of the joiner it merged through; the joiner is merged into main or still open.
			if tc.offDefault {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "release", own)
			} else if !tc.joins {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", own)
			} else {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", intermediate)
				if tc.joinerMerged {
					writeKnownMergeOnBase(t, f.database, settlementRepo, joiner, intermediate, "", "main", joined)
				} else {
					writeHead(t, f.database, settlementRepo, joiner, intermediate, "open", "")
				}
			}
			repository := settlementRepo
			if tc.renamed {
				repository = "acme/widgets-renamed"
				seedExec(t, f.database, "record the original pull at the provider's renamed repository", `update pull_request_heads
					set repo = $3 where repo = $1 and number = $2`, settlementRepo, settlementPull, repository)
				seedExec(t, f.database, "read the default branch of the renamed original repository", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repository, strings.Repeat("b", 40))
			}
			verifyFixturePullRepository(t, f.database, repository, settlementPull)

			productionSlots := func() []workflowstore.TaskSlot {
				var slots []workflowstore.TaskSlot
				for _, slot := range f.workflow(t).Tasks {
					if slot.Role == projectRole && slot.Serves != nil {
						slots = append(slots, slot)
					}
				}
				return slots
			}
			close := closeRig{routeTour: f.routeTour, project: legionProjectOf(f.issue.Key), issue: f.issue.Key, daemon: f.daemon}
			if tc.subject == "" {
				if slots := productionSlots(); len(slots) != 0 {
					t.Fatalf("an input with no proven protected delivery yielded production duties %+v", slots)
				}
				if row := taskAttemptIn(t, f.workflow(t), input); row.Delivered {
					t.Fatalf("an input whose joiner is still open counts as delivered: %+v", row)
				}
				reason := "waiting for the protected merge"
				if tc.offDefault {
					reason = "default branch with a merge commit"
				}
				wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)),
					apicode.CloseDeliveryMissing, "input", reason)
				if state := close.closeState(t, close.daemon); state.State != "open" || close.events(t, "issue.closed") != 0 {
					t.Fatalf("an unproven delivery let the issue close: %+v", state)
				}
				return
			}
			slots := productionSlots()
			if len(slots) != 1 || !slots[0].Ready {
				t.Fatalf("the protected delivery yielded production duties %+v, want one ready duty", slots)
			}
			check := takeGeneratedRolesTask(t, f, slots[0])
			worker := f.worker(t, "session-production-tester")
			binding := uuid.NewString()
			launch := map[string]any{
				"team_run": f.team, "session": worker.Token, "binding_id": binding,
				"repository": repository, "pull_request": settlementPull, "readiness_revision": f.launchRevision(t, check),
			}
			path := "/runs/" + check + "/launches/1" + durableReportBind
			wantStatus(t, "refuse production confirmation on the pull request head",
				f.call(t, http.MethodPut, path, f.daemon, withFields(launch, map[string]any{"revision": taskWorkflowHead})), http.StatusConflict)
			if tc.refusedMerge != "" {
				wantStatus(t, "refuse production confirmation on the intermediate merge",
					f.call(t, http.MethodPut, path, f.daemon, withFields(launch, map[string]any{"revision": tc.refusedMerge})), http.StatusConflict)
			}
			proposal := withFields(launch, map[string]any{"revision": tc.subject})
			if tc.renamed || tc.joins {
				delete(proposal, "repository")
				delete(proposal, "pull_request")
				delete(proposal, "revision")
			}
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm on the verified protected delivery",
				f.call(t, http.MethodPut, path, f.daemon, proposal), http.StatusOK))
			if pin := confirmed.Placement; pin == nil || pin.Repository != repository || pin.PullRequest != settlementPull || pin.Revision != tc.subject {
				t.Fatalf("production launch placement %+v does not pin the verified protected delivery %s", confirmed.Placement, tc.subject)
			}
			facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: taskWorkflowHead, Verdict: "pass"}
			wantStatus(t, "refuse a production report on the pull request head", f.submit(t, check, binding, worker, facts), http.StatusBadRequest)
			if tc.refusedMerge != "" {
				facts.Commit = tc.refusedMerge
				wantStatus(t, "refuse a production report on the intermediate merge", f.submit(t, check, binding, worker, facts), http.StatusBadRequest)
				if row := taskAttemptIn(t, f.workflow(t), check); row.Report != nil || row.PassStands {
					t.Fatalf("a refused intermediate report left a result: %+v", row)
				}
				wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseCheckPending, slots[0].Key)
				return
			}
			facts.Commit = tc.subject
			f.reportFor(t, check, binding, worker, facts)
			if row := taskAttemptIn(t, f.workflow(t), check); !row.PassStands || row.Decision != "pass" || row.Report == nil || row.Report.Commit != tc.subject {
				t.Fatalf("the pass at the verified protected delivery did not stand: %+v", row)
			}
			wantClosed(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), closeOutcomeClosed)
			if state := close.closeState(t, close.daemon); state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" ||
				close.events(t, "issue.closed") != 1 {
				t.Fatalf("the standing production pass did not verify close: %+v", state)
			}
		})
	}
}

func TestRelinkingEarlierProtectedMergeDoesNotOpenProductionCheckForCurrentWork(t *testing.T) {
	t.Parallel()
	const earlierPull, currentPull = settlementPull, settlementPull + 1
	const earlierTask, currentTask, productionRole = "earlier", "current", "tester"
	earlierHead, earlierMerge := taskWorkflowHead, strings.Repeat("a", 40)
	currentHead, currentMerge := strings.Repeat("c", 40), strings.Repeat("d", 40)
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	branch := "legion/" + f.issue.Key
	rig.holdSettlementRepository(t)
	rig.serveTaskPullIdentity(settlementRepo, currentPull)
	seedExec(t, f.database, "record the repository's default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40))

	selectWork := func(name string, generation int, role string) string {
		t.Helper()
		id := uuid.NewString()
		selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select "+name+" work", f.call(t, http.MethodPut, "/plans/"+id, f.daemon, map[string]any{
			"source": "default", "generation": generation, "production_check_role": role,
			"tasks": []map[string]any{{"id": name, "role": "implementer", "merges": true}},
		}), http.StatusOK))
		if selected.ID != id {
			t.Fatalf("select %s work returned plan %s, want %s", name, selected.ID, id)
		}
		return id
	}
	publishWork := func(task, head string, number int) (string, report.Receipt) {
		t.Helper()
		writeHead(t, f.database, settlementRepo, number, head, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, settlementRepo, number)
		seedExec(t, f.database, "complete attribution of the published pull", `
			update pull_request_heads set attribution_complete = true, head_ref = $3
			where repo = $1 and number = $2`, settlementRepo, number, branch)
		attempt := f.take(t, task, f.team)
		worker := f.worker(t, "session-"+task+"-production-input")
		return attempt, f.reportFor(t, attempt, f.confirm(t, attempt, f.team, worker), worker, report.Facts{
			Summary: "Published " + task + " work", Body: "{}", Commit: head,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: number},
		})
	}
	earlierURL := fmt.Sprintf("https://github.com/%s/pull/%d", settlementRepo, earlierPull)
	patchLinks := func(action string, links []model.ExternalLink) {
		t.Helper()
		issue := decodeBody[model.Issue](t, wantStatus(t, action, f.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
			"external_links": links,
		}), http.StatusOK))
		if len(issue.ExternalLinks) != len(links) || len(links) == 1 && issue.ExternalLinks[0].URL != earlierURL {
			t.Fatalf("%s returned external links %+v, want %+v", action, issue.ExternalLinks, links)
		}
	}
	refresh := func(number int) {
		t.Helper()
		deps := f.served.deps
		if err := deps.Attributor.RefreshPullRequestHead(t.Context(), f.database.Pool, deps.GitHub,
			deps.Events, nil, settlementRepo, number, time.Now()); err != nil {
			t.Fatalf("refresh pull request %d from GitHub: %v", number, err)
		}
	}
	mergePull := func(number int, head, merge string) {
		t.Helper()
		at := time.Now().UTC().Format(time.RFC3339Nano)
		payload := afterMergePull(f.issue.Key, number, head, branch, "main", merge, at)
		payload["updated_at"] = at
		f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, payload)
		})
		refresh(number)
	}
	pullIn := func(view workflowstore.TaskWorkflow, number int) workflowstore.TaskPull {
		t.Helper()
		for _, pull := range view.PullRequests {
			if pull.Repository == settlementRepo && pull.Number == number {
				return pull
			}
		}
		t.Fatalf("workflow is missing pull request %s#%d: %+v", settlementRepo, number, view.PullRequests)
		return workflowstore.TaskPull{}
	}
	requireAttribution := func(source string) {
		t.Helper()
		if got := countRows(t, f.database, `select count(*) from pull_request_heads
			where repo = $1 and number = $2 and issue_key = $3 and checked_at is not null
			  and attribution_complete and attribution_source = $4`, settlementRepo, earlierPull, f.issue.Key, source); got != 1 {
			t.Fatalf("the earlier pull's refreshed attribution is missing source %q and issue %s", source, f.issue.Key)
		}
	}

	links := []model.ExternalLink{{URL: earlierURL, Kind: "github_pr"}}
	patchLinks("link the earlier pull request", links)
	selectWork(earlierTask, 1, "")
	earlier, earlierReceipt := publishWork(earlierTask, earlierHead, earlierPull)
	mergePull(earlierPull, earlierHead, earlierMerge)
	requireAttribution("external_link")
	requireEarlierDelivery := func(view workflowstore.TaskWorkflow) workflowstore.TaskAttempt {
		t.Helper()
		attempt := taskAttemptIn(t, view, earlier)
		pull := pullIn(view, earlierPull)
		if !attempt.Delivered || attempt.Report == nil || attempt.Report.ID != earlierReceipt.ID ||
			!pull.Protected || pull.State != "merged" || pull.Head != earlierHead || pull.Merge != earlierMerge {
			t.Fatalf("the earlier protected delivery was lost: attempt=%+v pull=%+v", attempt, pull)
		}
		return attempt
	}
	requireEarlierDelivery(f.workflow(t))

	currentPlan := selectWork(currentTask, 2, productionRole)
	current, currentReceipt := publishWork(currentTask, currentHead, currentPull)
	for _, number := range []int{earlierPull, currentPull} {
		head, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, settlementRepo, number)
		if err != nil || head.Branch != branch || head.Issue != f.issue.Key {
			t.Fatalf("pull %d must be on the same branch %s of %s: head=%+v err=%v", number, branch, f.issue.Key, head, err)
		}
	}
	requireEarlierDelivery(f.workflow(t))
	patchLinks("unlink the earlier pull request during current work", []model.ExternalLink{})
	refresh(earlierPull)
	requireAttribution("branch")
	requireEarlierDelivery(f.workflow(t))
	patchLinks("relink the earlier pull request during current work", links)
	refresh(earlierPull)
	requireAttribution("external_link")

	relinked, plan := f.workflowWithPlan(t)
	retained := requireEarlierDelivery(relinked)
	pending := taskAttemptIn(t, relinked, current)
	if plan != currentPlan || retained.Current || !pending.Current || pending.Report == nil || pending.Report.ID != currentReceipt.ID {
		t.Fatalf("the relink must keep the old delivery separate from the current work: plan=%s earlier=%+v current=%+v", plan, retained, pending)
	}
	if pull := pullIn(relinked, currentPull); pull.State != "open" || pull.Head != currentHead || pending.Delivered {
		t.Errorf("relinking the earlier protected merge credited the current work: attempt=%+v pull=%+v", pending, pull)
	}
	productionSlots := func(view workflowstore.TaskWorkflow) []workflowstore.TaskSlot {
		var slots []workflowstore.TaskSlot
		for _, slot := range view.Tasks {
			if slot.Role == productionRole && slot.Serves != nil {
				slots = append(slots, slot)
			}
		}
		return slots
	}
	if slots := productionSlots(relinked); len(slots) != 0 {
		t.Errorf("relinking the earlier protected merge opened production duties for current work: %+v", slots)
	}

	mergePull(currentPull, currentHead, currentMerge)
	delivered := f.workflow(t)
	requireEarlierDelivery(delivered)
	if attempt, pull := taskAttemptIn(t, delivered, current), pullIn(delivered, currentPull); !attempt.Delivered || !pull.Protected || pull.Merge != currentMerge {
		t.Fatalf("the current protected merge did not deliver current work: attempt=%+v pull=%+v", attempt, pull)
	}
	slots := productionSlots(delivered)
	if len(slots) != 1 || !slots[0].Ready || *slots[0].Serves != pending.TaskKey {
		t.Fatalf("the current protected merge must open one ready production duty for %s: %+v", pending.TaskKey, slots)
	}
	check := takeGeneratedRolesTask(t, f, slots[0])
	taken := f.workflow(t)
	if inputs := taskAttemptIn(t, taken, check).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: current}}) {
		t.Fatalf("the production duty took inputs %+v, want only the current attempt %s", inputs, current)
	}
	tester := f.worker(t, "session-current-production-tester")
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the production check at the current protected merge", f.call(t,
		http.MethodPut, "/runs/"+check+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": tester.Token, "binding_id": uuid.NewString(),
			"readiness_revision": taskSlotIn(t, taken, slots[0].Key).ReadinessRevision,
		}), http.StatusOK))
	if pin := confirmed.Placement; pin == nil || pin.Repository != settlementRepo || pin.PullRequest != currentPull || pin.Revision != currentMerge {
		t.Fatalf("production placement %+v, want %s#%d at its own protected merge %s", pin, settlementRepo, currentPull, currentMerge)
	}
}
