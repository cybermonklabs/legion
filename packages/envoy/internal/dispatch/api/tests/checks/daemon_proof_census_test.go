//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestDaemonProofCensusReportsOpenPullRequestLosses(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted := h.Origin.SHA("p11")
	work := h.Origin.Clone(t)
	base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance the base", map[string]string{"base.txt": "a base change\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", accepted)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, head)
	db := api.ServerDepsForTest(r.served).Store
	apitest.WriteHead(t, db, r.repo, 70, head, "open", r.issue)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, r.repo)
	h.Exec(`insert into pull_request_window_facts (repo, number, head_sha, draft) values ($1, 70, $2, true)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, draft = true`, r.repo, head)
	acceptancePlan(t, r, []string{"acceptance:owner", "acceptance:owner"}, 2)
	old := censusRun(t, r, "GATE", false, 1, 10, accepted, 0)
	censusRun(t, r, "OTHER", true, 1, 20, accepted, 70)
	censusRun(t, r, "GATE", true, 2, 10, head, 0)
	r.base = base
	requireAcceptanceReadiness(t, r, head, true)

	makePull := func(n int, state string, steps []string) gateRig {
		t.Helper()
		pull := r
		pull.issue = apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, r.handler, map[string]any{
			"project": "GATE", "title": "Open pull request for the census", "force": true,
		})).Key
		apitest.WriteHead(t, db, r.repo, n, head, state, pull.issue)
		acceptancePlan(t, pull, steps, 2)
		return pull
	}
	classification := makePull(71, "open", []string{"implementer"})
	history := censusRun(t, classification, "GATE", false, 1, 10, "", 71)
	proven := makePull(72, "open", []string{"acceptance:owner"})
	censusRun(t, proven, "GATE", true, 1, 10, accepted, 72)
	closed := makePull(73, "closed", []string{"acceptance:owner"})
	censusRun(t, closed, "GATE", false, 1, 10, accepted, 73)
	sameSlot := makePull(74, "open", []string{"acceptance:owner", "acceptance:owner"})
	censusRun(t, sameSlot, "GATE", true, 1, 10, accepted, 74)
	latest := censusRun(t, sameSlot, "GATE", false, 1, 20, head, 0)
	censusRun(t, sameSlot, "GATE", true, 2, 20, head, 0)
	branch := makePull(75, "open", []string{"implementer"})
	censusRun(t, branch, "GATE", false, 1, 10, "", 75)
	h.Exec(`update pull_request_heads set head_ref = $1 where repo = $2 and number = 75`, "legion/"+branch.issue+".verify", r.repo)

	gateLink := makePull(76, "open", []string{"implementer"})
	gateHistory := censusRun(t, gateLink, "GATE", false, 1, 10, "", 76)
	apitest.CreateTestProject(t, r.handler, "ZALT")
	otherLink := r
	otherLink.issue = testserver.CreateProjectIssue(t, r.handler, "ZALT", "External pull request attribution", "Read the alternative link.")
	otherHistory := censusRun(t, otherLink, "ZALT", false, 1, 10, "", 76)
	prURL := "https://github.com/" + r.repo + "/pull/76"
	h.Exec(`update pull_request_heads set issue_key = null, url = $1 where repo = $2 and number = 76`, prURL, r.repo)
	upperURL := "https://github.com/" + strings.ToUpper(r.repo) + "/pull/76"
	h.Exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $3, 'url'), ($2, $4, 'url')`, gateLink.issue, otherLink.issue, prURL, upperURL)

	both := makePull(77, "open", []string{"acceptance:owner"})
	bothRun := censusRun(t, both, "GATE", false, 1, 10, head, 77)
	offLegion := makePull(78, "open", []string{"acceptance:owner"})
	offLegionRun := censusRun(t, offLegion, "GATE", false, 1, 10, head, 0)
	onLegion := makePull(79, "open", []string{"acceptance:owner"})
	onLegionRun := censusRun(t, onLegion, "GATE", false, 1, 10, head, 0)
	h.Exec(`update pull_request_heads set head_ref = $1 where repo = $2 and number = 79`, "legion/"+onLegion.issue, r.repo)
	for number, pull := range map[int]gateRig{78: offLegion, 79: onLegion} {
		h.Exec(`update issues set assignee = 'alice' where key = $1`, pull.issue)
		body := assigneeAcceptanceBody(head, apitest.At(30))
		body["repo"], body["pull_request"] = r.repo, number
		path := "/api/v2/issues/" + pull.issue + "/steps/" + workflowstore.AcceptanceStepID(pull.issue, r.repo, number, head)
		if response := apitest.DispatchRequest(t, r.handler, http.MethodPut, path, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("seed assignee acceptance for #%d: %d %s", number, response.Code, response.Body.String())
		}
	}

	witness := censusInventory(r.repo, map[int]string{
		70: head, 71: head, 72: head, 74: head, 75: head, 76: head, 77: head, 78: head, 79: head,
	})
	before, err := workflowstore.IssueSteps(t.Context(), db.Pool, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	report := r.gate.DaemonProofCensus(t.Context(), []string{r.repo}, witness)
	type finding struct {
		number                             int
		issue, head, selector, reason, run string
	}
	got := []finding{}
	for _, row := range report.Rows {
		for _, loss := range row.Losses {
			for _, run := range loss.Runs {
				got = append(got, finding{row.Number, loss.Issue, row.Head, loss.Selector, loss.Reason, run.ID})
				if run.Task != "a" || run.Place != 1 {
					t.Errorf("run %s has task/place %s/%d, want a/1", run.ID, run.Task, run.Place)
				}
			}
		}
	}
	want := []finding{
		{70, r.issue, head, "current_gate", "standing_daemon_acceptance", old},
		{71, classification.issue, head, "per_pull_request", "legion_classification", history},
		{74, sameSlot.issue, head, "current_gate", "standing_daemon_acceptance", latest},
		{74, sameSlot.issue, head, "cutover_gate", "standing_daemon_acceptance", latest},
		{76, gateLink.issue, head, "cutover_gate", "legion_classification", gateHistory},
		{76, otherLink.issue, head, "per_pull_request", "legion_classification", otherHistory},
		{77, both.issue, head, "per_pull_request", "legion_classification", bothRun},
		{77, both.issue, head, "current_gate", "standing_daemon_acceptance", bothRun},
		{77, both.issue, head, "cutover_gate", "standing_daemon_acceptance", bothRun},
		{78, offLegion.issue, head, "current_gate", "standing_daemon_acceptance", offLegionRun},
		{79, onLegion.issue, head, "current_gate", "standing_daemon_acceptance", onLegionRun},
		{79, onLegion.issue, head, "cutover_gate", "standing_daemon_acceptance", onLegionRun},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("census findings = %+v, want %+v (report %+v)", got, want, report)
	}
	if report.Status != "complete" || report.Examined != 9 {
		t.Fatalf("census status/examined = %s/%d, want complete/9", report.Status, report.Examined)
	}
	after, err := workflowstore.IssueSteps(t.Context(), db.Pool, r.issue)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("census changed stored workflow records: %v", err)
	}
	requireAcceptanceReadiness(t, r, head, true)

	t.Run("direct witness without a stored base", func(t *testing.T) {
		h.Exec(`update merge_window_repositories set base_sha = '' where repo = $1`, r.repo)
		direct := witness[r.repo]
		direct.DirectBase = &base
		witness[r.repo] = direct
		got := r.gate.DaemonProofCensus(t.Context(), []string{r.repo}, witness)
		if got.Status != "complete" || !reflect.DeepEqual(got.Rows, report.Rows) {
			t.Fatalf("census with the direct branch base = %+v, want the same findings as the stored base", got)
		}
		var storedBase string
		if err := db.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`, r.repo).Scan(&storedBase); err != nil || storedBase != "" {
			t.Fatalf("census wrote the window base: %q, %v", storedBase, err)
		}
	})
}

func TestDaemonProofCensusUsesExplicitGateClaim(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, false)
	head := h.Origin.SHA("p11")
	acceptancePlan(t, r, []string{"acceptance:owner"}, 2)
	run := censusRun(t, r, "GATE", false, 1, 10, head, 0)
	broad := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, r.handler, map[string]any{
		"project": "GATE", "title": "Issue from broad pull request attribution", "force": true,
	})).Key
	db := api.ServerDepsForTest(r.served).Store
	apitest.WriteHead(t, db, r.repo, 70, head, "open", broad)
	h.Exec(`
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, true
		from pull_request_heads where repo = $2 and number = 70`, r.issue, r.repo)
	witness := censusInventory(r.repo, map[int]string{70: head})
	botPass := witness[r.repo]
	botPass.ClaimsOnly = true
	witness[r.repo] = botPass

	report := r.gate.DaemonProofCensus(t.Context(), []string{r.repo}, witness)
	want := []apiMoveDelivery.DaemonProofRow{{
		Repo: r.repo, Number: 70, Head: head, Issue: r.issue,
		Losses: []apiMoveDelivery.DaemonProofLoss{
			{Selector: "current_gate", Reason: "standing_daemon_acceptance", Issue: r.issue, Runs: []apiMoveDelivery.DaemonProofRun{{Task: "a", Place: 1, ID: run}}},
			{Selector: "cutover_gate", Reason: "standing_daemon_acceptance", Issue: r.issue, Runs: []apiMoveDelivery.DaemonProofRun{{Task: "a", Place: 1, ID: run}}},
		},
	}}
	if report.Status != "complete" || report.Examined != 1 || !reflect.DeepEqual(report.Rows, want) {
		t.Fatalf("census did not use the explicit claim instead of broad attribution %s: %+v, want rows %+v", broad, report, want)
	}
}

func TestDaemonProofCensusReportsUnknownInsteadOfZero(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, false)
	db := api.ServerDepsForTest(r.served).Store
	head := h.Origin.SHA("p11")
	repos := []string{r.repo}
	known := map[int]string{70: head, 71: head}
	check := func(witness map[string]delivery.OpenPullInventory, status, reason string, stored, inventory int, unread ...apiMoveDelivery.DaemonProofRow) {
		t.Helper()
		report := r.gate.DaemonProofCensus(t.Context(), repos, witness)
		if report.Status != status || !slices.EqualFunc(report.Rows, unread, func(got, want apiMoveDelivery.DaemonProofRow) bool {
			return reflect.DeepEqual(got, want)
		}) {
			t.Fatalf("census status/rows = %s/%+v, want %s/%+v", report.Status, report.Rows, status, unread)
		}
		if len(report.Repositories) != 1 {
			t.Fatalf("census reported %d repositories, want one", len(report.Repositories))
		}
		coverage := report.Repositories[0]
		if coverage.Repo != r.repo || coverage.Status != status || coverage.Reason != reason ||
			coverage.Stored != stored || coverage.Inventory != inventory {
			t.Fatalf("repository coverage = %+v, want %s %s reason %q with %d stored heads and %d inventory heads",
				coverage, r.repo, status, reason, stored, inventory)
		}
		if reason == "every_pull_request_pass_missing" {
			if coverage.PassID != "" || !coverage.PassAt.IsZero() {
				t.Fatalf("repository coverage claims a pass it could not verify: %+v", coverage)
			}
		} else if coverage.PassID == "" || !coverage.PassAt.Equal(witness[r.repo].PassAt) {
			t.Fatalf("repository coverage lacks the completed pass: %+v", coverage)
		}
		if status == "complete" && report.Examined != 2 {
			t.Fatalf("complete zero must examine both heads: %+v", report)
		}
	}
	check(censusInventory(r.repo, known), "incomplete", "inventory_mismatch", 1, 2,
		apiMoveDelivery.DaemonProofRow{Repo: r.repo, Number: 71, Head: head, Unread: []string{"stored_head_missing"}})
	apitest.WriteHead(t, db, r.repo, 71, head, "open", r.issue)
	check(censusInventory(r.repo, known), "complete", "", 2, 2)
	check(nil, "incomplete", "every_pull_request_pass_missing", 2, 0)
	wrongRepo := censusInventory(r.repo, known)
	pass := wrongRepo[r.repo]
	pass.Repo = "acme/other"
	wrongRepo[r.repo] = pass
	check(wrongRepo, "incomplete", "every_pull_request_pass_missing", 2, 0)
	check(censusInventory(r.repo, map[int]string{}), "incomplete", "inventory_mismatch", 2, 0,
		apiMoveDelivery.DaemonProofRow{Repo: r.repo, Number: 70, Head: head, Issue: r.issue, Unread: []string{"not_in_open_inventory"}},
		apiMoveDelivery.DaemonProofRow{Repo: r.repo, Number: 71, Head: head, Issue: r.issue, Unread: []string{"not_in_open_inventory"}})
	check(censusInventory(r.repo, map[int]string{70: apitest.HeadX, 71: head}), "incomplete", "inventory_mismatch", 2, 2,
		apiMoveDelivery.DaemonProofRow{Repo: r.repo, Number: 70, Head: head, InventoryHead: apitest.HeadX, Issue: r.issue, Unread: []string{"head_mismatch"}})
	apitest.WriteHead(t, db, r.repo, 71, head, "open", "")
	check(censusInventory(r.repo, known), "complete", "", 2, 2)
	h.Exec(`update pull_request_heads set checked_at = null where repo = $1 and number = 71`, r.repo)
	check(censusInventory(r.repo, known), "incomplete", "pull_request_unread", 2, 2,
		apiMoveDelivery.DaemonProofRow{Repo: r.repo, Number: 71, Head: head, Unread: []string{"attribution_unread"}})
	apitest.WriteHead(t, db, r.repo, 71, head, "open", r.issue)
	h.Exec(`update pull_request_heads set checked_at = now() where repo = $1 and number = 71`, r.repo)
	acceptancePlan(t, r, []string{"acceptance:owner"}, 2)
	censusRun(t, r, "GATE", false, 1, 10, apitest.HeadX, 0)
	withoutWorker := apiMoveDelivery.NewGateReader((*api.ServerDepsForTest(api.GateReaderSForTest(r.gate))), nil)
	unavailable := withoutWorker.DaemonProofCensus(t.Context(), repos, censusInventory(r.repo, known))
	if unavailable.Status != "incomplete" || unavailable.Examined != 0 || len(unavailable.Rows) != 2 {
		t.Fatalf("missing carry evidence should be incomplete for both heads: %+v", unavailable)
	}
	for i, row := range unavailable.Rows {
		if row.Number != 70+i || !slices.Equal(row.Unread, []string{"current_gate_carry_unread", "cutover_gate_carry_unread"}) {
			t.Errorf("head #%d does not name both unread carry decisions: %+v", 70+i, row)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	failed := r.gate.DaemonProofCensus(ctx, repos, censusInventory(r.repo, known))
	if failed.Status != "incomplete" || failed.Examined != 0 {
		t.Fatalf("failed database read became an all-clear: %+v", failed)
	}
	empty := r.gate.DaemonProofCensus(t.Context(), nil, nil)
	if empty.Status != "unknown" || empty.Examined != 0 {
		t.Fatalf("empty scope became an all-clear: %+v", empty)
	}
	empty = r.gate.DaemonProofCensus(t.Context(), []string{"acme/empty"}, censusInventory("acme/empty", map[int]string{}))
	if empty.Status != "unknown" || empty.Examined != 0 {
		t.Fatalf("empty inventory became an all-clear: %+v", empty)
	}
}

func censusInventory(repo string, heads map[int]string) map[string]delivery.OpenPullInventory {
	return map[string]delivery.OpenPullInventory{repo: {Repo: repo, PassAt: time.Now(), Heads: heads}}
}

func censusRun(t *testing.T, r gateRig, project string, proven bool, place, start int, commit string, number int) string {
	t.Helper()
	write := workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: r.issue, Task: new("a"), Kind: new(workflowstore.StepKindStep),
		Place: &place, Generation: new(int64(2)), Role: new(workflowstore.RoleAcceptance), StartedAt: new(apitest.At(start)),
	}
	if commit != "" {
		write.Result, write.EndCommit, write.EndedAt = new(workflowstore.ResultPassed), &commit, new(apitest.At(start+1))
	}
	if number != 0 {
		write.PullRequest = &workflowstore.StepPullRequest{Repo: r.repo, Number: number}
	}
	maker := model.Actor{Kind: "session", ID: core.LegionDaemonSessionOf(project + "-1"), Proven: proven}
	err := pgx.BeginFunc(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(t.Context(), tx, write, maker, apitest.At(start))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return write.ID
}
