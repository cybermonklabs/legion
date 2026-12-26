package api

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTaskMergeGateKeepsJoinedComponentReviews(t *testing.T) {
	testJoinedComponentContent(t, false)
}

func TestNativeJoinedTaskProofWithoutMergeBot(t *testing.T) {
	testJoinedComponentContent(t, true)
}

func testJoinedComponentContent(t *testing.T, settleWithoutBot bool) {
	t.Helper()
	cases := []struct {
		name         string
		joinRunner   bool
		changeRunner bool
		advanceBase  bool
		wantFailing  []string
		wantCarries  int
	}{
		{name: "missing_runner", wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "changed_runner", joinRunner: true, changeRunner: true, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "advanced_base", joinRunner: true, changeRunner: true, advanceBase: true, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "complete_join", joinRunner: true, wantCarries: 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := taskSettlementFixture{taskWorkflowRig: newTaskWorkflowRig(t), team: uuid.NewString()}
			h := mergewindowtest.NewHarness(t, f.database)
			const (
				repo       = mergewindowtest.Repo
				joinPull   = settlementPull
				apiPull    = joinPull + 1
				runnerPull = joinPull + 2
				wrongPull  = joinPull + 3
				sinkBranch = "joined-gate-sink"
				apiPath    = "api-component.txt"
				runnerPath = "runner-component.txt"
				firstPath  = "runner-first.txt"
			)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			work := h.Origin.Clone(t)
			git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
			base := h.Origin.SHA("main")
			currentBase := base
			fork := git("rev-parse", base+"^1")
			apiHead := h.Origin.Commit(t, work, fork, "Implement API component", map[string]string{apiPath: "api\n"})
			runnerParent := fork
			changedPath := runnerPath
			if tc.advanceBase {
				runnerParent = h.Origin.Commit(t, work, fork, "Implement first runner change", map[string]string{firstPath: "reviewed first change\n"})
				changedPath = firstPath
			}
			runnerHead := h.Origin.Commit(t, work, runnerParent, "Implement runner component", map[string]string{runnerPath: "runner\n"})
			git("checkout", "--quiet", "--detach", apiHead)
			git("merge", "--quiet", "--no-ff", "-m", "Merge main into the API component", base)
			if tc.joinRunner {
				git("merge", "--quiet", "--no-ff", "-m", "Join runner and API components", runnerHead)
			}
			joined := git("rev-parse", "HEAD")
			joinHead := joined
			if tc.changeRunner {
				joinHead = h.Origin.Commit(t, work, joined, "Change runner after joining both reviewed components", map[string]string{changedPath: "changed runner\n"})
				if parent, changed := git("rev-parse", joinHead+"^1"), git("diff", "--name-only", joined, joinHead); parent != joined || changed != changedPath {
					t.Fatalf("the later commit has parent %s and changes %q, want %s and only %s", parent, changed, joined, changedPath)
				}
			}
			if apiHead == runnerHead || apiHead == joinHead || runnerHead == joinHead {
				t.Fatalf("fixture requires three distinct heads: API=%s runner=%s sink=%s", apiHead, runnerHead, joinHead)
			}
			if got := git("merge-base", apiHead, joinHead); got != apiHead {
				t.Fatalf("API commit %s is missing from sink %s; merge-base=%s", apiHead, joinHead, got)
			}
			if got := git("merge-base", runnerHead, joinHead); (got == runnerHead) != tc.joinRunner {
				t.Fatalf("runner commit %s under sink %s: merge-base=%s, want ancestor=%t", runnerHead, joinHead, got, tc.joinRunner)
			}
			if git("show", apiHead+":"+apiPath) != "api" || git("show", joinHead+":"+apiPath) != "api" ||
				git("show", runnerHead+":"+runnerPath) != "runner" {
				t.Fatal("the fixture did not preserve the original API content or store the reviewed runner content")
			}
			switch {
			case tc.changeRunner:
				if original := git("show", runnerHead+":"+changedPath); git("show", joined+":"+changedPath) != original ||
					git("show", joinHead+":"+changedPath) != "changed runner" || original == "changed runner" {
					t.Fatal("the fixture did not change the reviewed runner content in a later commit")
				}
			case tc.joinRunner:
				if git("show", joinHead+":"+runnerPath) != "runner" {
					t.Fatal("the fixture did not preserve the reviewed runner content")
				}
			default:
				if git("ls-tree", joinHead, "--", runnerPath) != "" {
					t.Fatal("the sink with the missing runner unexpectedly contains the runner path")
				}
			}

			push := func(branch, head string) {
				t.Helper()
				ref := "refs/heads/" + branch
				git("push", "--quiet", "origin", head+":"+ref)
				if observed := h.Origin.Git(t, h.Origin.Repository(), "rev-parse", ref); observed != head {
					t.Fatalf("observed %s at %s, want %s", ref, observed, head)
				}
			}
			advanceMain := func(head string) {
				t.Helper()
				push("main", head)
				h.PushMain(currentBase, head)
				var observed string
				if err := f.database.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1 and default_branch = 'main'`, repo).Scan(&observed); err != nil || observed != head {
					t.Fatalf("protected main observation: got %s, err=%v, want %s", observed, err, head)
				}
				currentBase = head
			}
			openPull := func(number int, branch, head string) {
				t.Helper()
				push(branch, head)
				h.Open(number, f.issue.Key, head, branch, "main")
				verifyFixturePullRepository(t, f.database, repo, number)
			}
			openPull(apiPull, "joined-gate-api", apiHead)
			openPull(runnerPull, "joined-gate-runner", runnerHead)
			openPull(joinPull, sinkBranch, joinHead)
			t.Logf("%s %s#%d base=%s head=%s API=%s runner=%s", f.issue.Key, repo, joinPull, base, joinHead, apiHead, runnerHead)

			f.setPlan(t,
				map[string]any{"id": "api", "role": "implementer", "merges": false},
				map[string]any{"id": "runner", "role": "implementer", "merges": false},
				map[string]any{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
				map[string]any{"id": "runner-review", "role": "reviewer", "attests": []string{"runner"}},
				withFields(joinedTask(), map[string]any{"needs": []string{"api", "runner"}}),
				reviewOfJoin("final-review"),
				map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"final-review"}},
			)
			run := func(task string, worker tourCaller, head string, pull int, body string) report.Receipt {
				t.Helper()
				attempt := f.take(t, task, f.team)
				binding := uuid.NewString()
				wantStatus(t, "confirm "+task+" at its exact head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, report.Binding{
					TeamRun: f.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
					Repository: repo, PullRequest: pull, Revision: head, ReadinessRevision: f.launchRevision(t, attempt),
				}), http.StatusOK)
				return f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
			}
			apiWork := run("api", f.worker(t, "session-joined-api"), apiHead, apiPull, "{}")
			runnerWork := run("runner", f.worker(t, "session-joined-runner"), runnerHead, runnerPull, "{}")
			apiReview := run("api-review", f.worker(t, "session-joined-api-review"), apiHead, apiPull, "{}")
			runnerReview := run("runner-review", f.worker(t, "session-joined-runner-review"), runnerHead, runnerPull, "{}")
			join := run("join", f.worker(t, "session-joined-joiner"), joinHead, joinPull, "")
			source := taskAttemptIn(t, f.workflow(t), join.Run)
			assertMergers := func(stage string, want int) {
				t.Helper()
				var count int
				for _, slot := range f.workflow(t).Tasks {
					if slot.Role != "merger" || !slot.Ready {
						continue
					}
					if slot.Serves == nil || *slot.Serves != source.TaskKey {
						t.Fatalf("%s: unexpected ready merger %+v, the sink serves %s", stage, slot, source.TaskKey)
					}
					count++
				}
				if count != want {
					t.Fatalf("%s: ready mergers=%d, want %d", stage, count, want)
				}
			}
			assertMergers("before final review and owner acceptance", 0)

			transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
			deps := f.served.deps
			deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
			ownerName, repositoryName, _ := strings.Cut(repo, "/")
			token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), ownerName, repositoryName)
			if err != nil {
				t.Fatal(err)
			}
			transport.contentsToken = token
			for _, control := range []struct {
				left, right string
				contains    bool
			}{{apiHead, joinHead, false}, {joinHead, apiHead, true}} {
				held, err := deps.GitHub.CommitOnBranch(t.Context(), token, ownerName, repositoryName, control.left, control.right)
				calls := transport.comparisons(control.left, control.right)
				if err != nil || held != control.contains || calls != 1 {
					t.Fatalf("compare control %s...%s: contains=%t calls=%d err=%v, want %t and one local read",
						control.left, control.right, held, calls, err, control.contains)
				}
			}

			gate := NewGateReader(deps, h.Evaluator.Worker)
			if !settleWithoutBot {
				before, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, base, joinPull)
				if err != nil || !before.Read || !before.AcceptanceRequired || before.AcceptancePassed || !slices.Contains(before.Failing, "task_check:final-review") {
					t.Fatalf("before final review and owner acceptance: %+v, err=%v", before, err)
				}
			}
			finalReview := run("final-review", f.worker(t, "session-joined-final-review"), joinHead, joinPull, "{}")
			owner := f.worker(t, "session-joined-architect")
			wantStatus(t, "the daemon names the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			assertMergers("after final review but before owner acceptance", 0)
			if settleWithoutBot {
				h.Exec(`delete from check_states_owed where issue_key = $1`, f.issue.Key)
			}
			accept := run("accept", owner, joinHead, joinPull, "")
			if settleWithoutBot {
				marks := countRows(t, f.database, `select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, f.issue.Key)
				if marks == 0 {
					t.Fatal("the owner receipt did not wake the existing check settler")
				}
			}
			if tc.advanceBase {
				git("checkout", "--quiet", "--detach", base)
				git("merge", "--quiet", "--no-ff", "-m", "Merge the first runner commit into main", runnerParent)
				advanced := git("rev-parse", "HEAD")
				if original, later := git("merge-base", base, runnerHead), git("merge-base", advanced, runnerHead); original != fork || later != runnerParent {
					t.Fatalf("runner merge-base moved from %s to %s, want %s to %s", original, later, fork, runnerParent)
				}
				advanceMain(advanced)
				preserved, err := deps.GitHub.JoinedComponentPreserved(t.Context(), token, ownerName, repositoryName, currentBase, runnerHead, joinHead)
				if err != nil || !preserved || transport.comparisons(currentBase, runnerHead) != 1 {
					t.Fatalf("advanced-base control: using current main for the runner gave preserved=%t err=%v, want one compare and a pass", preserved, err)
				}
				t.Logf("main advanced from %s to %s; its runner merge-base is now %s", base, currentBase, runnerParent)
			}

			standing := f.workflow(t)
			if pull := standing.Pull(repo, joinPull); pull == nil || pull.Head != joinHead || pull.State != "open" || pull.Base != "main" {
				t.Fatalf("native workflow did not observe the exact open sink targeting main: %+v", pull)
			}
			for _, check := range []struct {
				receipt       report.Receipt
				input         report.Receipt
				head, session string
				pull          int
				attests       bool
			}{
				{apiReview, apiWork, apiHead, "session-joined-api-review", apiPull, true},
				{runnerReview, runnerWork, runnerHead, "session-joined-runner-review", runnerPull, true},
				{finalReview, join, joinHead, "session-joined-final-review", joinPull, true},
				{accept, finalReview, joinHead, owner.Token, joinPull, false},
			} {
				a := taskAttemptIn(t, standing, check.receipt.Run)
				input := taskAttemptIn(t, standing, check.input.Run)
				launch := a.LatestLaunch()
				if !a.PassStands || a.Report == nil || a.Report.ID != check.receipt.ID || a.Report.Commit != check.head ||
					launch == nil || launch.Session != check.session || launch.Placement == nil || launch.Placement.Revision != check.head ||
					launch.Placement.Repository != repo || launch.Placement.PullRequest != check.pull ||
					!slices.Equal(a.Inputs, []workflowstore.AttemptInput{{Attempt: input.ID, Attests: check.attests}}) ||
					(check.attests && !slices.Equal(a.Independent, []string{input.TaskKey})) {
					t.Fatalf("%s: expected standing report %s on %s#%d at %s for input %s, got %+v", a.Task, check.receipt.ID, repo, check.pull, check.head, input.Task, a)
				}
			}
			for _, work := range []struct {
				receipt report.Receipt
				head    string
				pull    int
			}{{apiWork, apiHead, apiPull}, {runnerWork, runnerHead, runnerPull}, {join, joinHead, joinPull}} {
				producer := taskAttemptIn(t, standing, work.receipt.Run)
				target := producer.ResultPullRequest()
				if !producer.PassStands || producer.Report == nil || producer.Report.ID != work.receipt.ID ||
					producer.Report.Commit != work.head || target == nil || target.Repository != repo || target.Number != work.pull {
					t.Fatalf("work receipt %s did not stand for %s#%d at %s: %+v", work.receipt.ID, repo, work.pull, work.head, producer)
				}
			}
			sink := taskAttemptIn(t, standing, join.Run)
			wantInputs := []string{apiWork.Run, runnerWork.Run}
			slices.Sort(wantInputs)
			var gotInputs []string
			for _, input := range sink.Inputs {
				if input.Attests {
					t.Fatalf("the join misbound its work input: %+v", input)
				}
				gotInputs = append(gotInputs, input.Attempt)
			}
			slices.Sort(gotInputs)
			if !slices.Equal(gotInputs, wantInputs) {
				t.Fatalf("the join's component attempts are %v, want %v", gotInputs, wantInputs)
			}

			assertCarries := func(stage, head string, wantTotal int, want []string) {
				t.Helper()
				var total int
				var got []string
				if err := f.database.Pool.QueryRow(t.Context(), `
					select count(*), coalesce(array_agg(receipt_id::text order by receipt_id) filter (
						where repository = $2 and pull_request = $3 and base_ref = 'main' and base_sha = $4 and head_sha = $5
					), '{}'::text[])
					from workflow_task_carried_heads where issue_key = $1`, f.issue.Key, repo, joinPull, currentBase, head).Scan(&total, &got); err != nil {
					t.Fatalf("%s: read report carries for %s: %v", stage, f.issue.Key, err)
				}
				if total != wantTotal || !slices.Equal(got, want) {
					t.Fatalf("%s: got %d carries with receipts %v at %s#%d base=%s head=%s, want %d total and receipts %v there",
						stage, total, got, repo, joinPull, currentBase, head, wantTotal, want)
				}
			}
			readSink := func(stage string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, currentBase, joinPull)
				if err != nil || !result.Read || !result.AcceptanceRequired || !result.AcceptancePassed || !slices.Equal(result.Failing, tc.wantFailing) {
					t.Fatalf("%s: got %+v, err=%v, want standing acceptance and failing=%v", stage, result, err, tc.wantFailing)
				}
				t.Logf("%s: acceptance=%t failing=%v", stage, result.AcceptancePassed, result.Failing)
			}
			assertUnbound := func(number int, head string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, head, repo, currentBase, number)
				if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_pull_request_binding"}) {
					t.Fatalf("unbound target %s#%d at %s: got %+v, err=%v, want task_pull_request_binding", repo, number, head, result, err)
				}
			}
			var wantReceipts []string
			var wantMergers int
			if tc.wantCarries > 0 {
				wantReceipts = []string{apiWork.ID, runnerWork.ID, apiReview.ID, runnerReview.ID, join.ID}
				slices.Sort(wantReceipts)
				wantMergers = 1
			}

			assertCarries("before joined verification", joinHead, 0, nil)
			assertMergers("before joined verification", 0)
			apiComparisons := transport.comparisons(joinHead, apiHead)
			runnerComparisons := transport.comparisons(joinHead, runnerHead)
			apiBaseComparisons := transport.comparisons(base, apiHead)
			runnerBaseComparisons := transport.comparisons(base, runnerHead)
			currentRunnerBaseComparisons := transport.comparisons(currentBase, runnerHead)
			if settleWithoutBot {
				settler := newCheckStatesSettler(deps, nil, checkStatesTestSchedule, checkStatesHooks{})
				if _, err := settler.settleRound(t.Context(), f.issue.Key); err != nil {
					t.Fatalf("settle the joined pull without a merge bot: %v", err)
				}
			} else {
				readSink("direct gate")
			}
			apiSinkReads := transport.comparisons(joinHead, apiHead) - apiComparisons
			runnerSinkReads := transport.comparisons(joinHead, runnerHead) - runnerComparisons
			apiBaseReads := transport.comparisons(base, apiHead) - apiBaseComparisons
			runnerBaseReads := transport.comparisons(base, runnerHead) - runnerBaseComparisons
			if apiSinkReads == 0 || runnerSinkReads == 0 || apiBaseReads == 0 || (runnerBaseReads > 0) != tc.joinRunner {
				t.Fatalf("exact comparisons made by verification: sink/API=%d sink/runner=%d base/API=%d base/runner=%d (runner ancestor=%t)",
					apiSinkReads, runnerSinkReads, apiBaseReads, runnerBaseReads, tc.joinRunner)
			}
			if tc.advanceBase && transport.comparisons(currentBase, runnerHead) != currentRunnerBaseComparisons {
				t.Fatal("the gate used the advanced main commit as the basis for the earlier runner report")
			}
			assertCarries("after joined verification", joinHead, tc.wantCarries, wantReceipts)
			assertMergers("after joined verification", wantMergers)
			t.Logf("joined verification left %d exact carries and %d ready mergers", tc.wantCarries, wantMergers)
			if settleWithoutBot {
				readSink("read after native settlement")
			}
			assertUnbound(apiPull, apiHead)
			assertUnbound(runnerPull, runnerHead)
			if tc.wantCarries == 0 {
				assertCarries("after refusal and pull-scope controls", joinHead, 0, nil)
				assertMergers("after refusal and pull-scope controls", 0)
				return
			}

			openPull(wrongPull, "joined-gate-wrong-target", joinHead)
			events := func() int64 {
				t.Helper()
				return countRows(t, f.database, `select count(*) from events where issue_key = $1`, f.issue.Key)
			}
			beforeReplay := events()
			assertUnbound(wrongPull, joinHead)
			readSink("replay at the same sink, base, and head")
			if got := events(); got != beforeReplay {
				t.Fatalf("wrong-target read and identical replay changed the issue event count from %d to %d", beforeReplay, got)
			}
			assertCarries("after replay", joinHead, tc.wantCarries, wantReceipts)
			assertMergers("after replay", 1)

			advanceMain(h.Origin.Commit(t, work, currentBase, "Advance main without changing either component", map[string]string{"main-only-content.txt": "main\n"}))
			assertCarries("after main advanced without moving the sink", joinHead, tc.wantCarries, nil)
			assertMergers("after main advanced without moving the sink", 0)
			readSink("verify the same sink against the new protected base")
			assertCarries("after verifying the new protected base", joinHead, 2*tc.wantCarries, wantReceipts)
			assertMergers("after verifying the new protected base", 1)

			moved := h.Origin.Commit(t, work, joinHead, "Move the sink with a new runner edit", map[string]string{runnerPath: "new sink head\n"})
			push(sinkBranch, moved)
			h.Push(joinPull, moved)
			verifyFixturePullRepository(t, f.database, repo, joinPull)
			afterPush := f.workflow(t)
			if pull := afterPush.Pull(repo, joinPull); pull == nil || pull.Head != moved || pull.State != "open" || pull.Base != "main" {
				t.Fatalf("native workflow did not observe %s#%d move to %s: %+v", repo, joinPull, moved, pull)
			}
			assertMergers("after the observed sink head moved", 0)
			result, err := gate.ResultsAt(t.Context(), f.issue.Key, moved, repo, currentBase, joinPull)
			if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_delivery_head"}) {
				t.Fatalf("gate at the moved sink: got %+v, err=%v, want task_delivery_head", result, err)
			}
			assertCarries("after reading the moved sink", moved, 2*tc.wantCarries, nil)
			assertMergers("after reading the moved sink", 0)
		})
	}
}

type joinedContentGitTransport struct {
	dir           string
	env           []string
	contentsToken string
	mu            sync.Mutex
	compared      map[[2]string]int
}

func (g *joinedContentGitTransport) comparisons(left, right string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.compared[[2]string{left, right}]
}

func (g *joinedContentGitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !net.ParseIP(request.URL.Hostname()).IsLoopback() {
		return nil, fmt.Errorf("joined-content fixture requires a loopback GitHub endpoint")
	}
	path := githubtest.Path(request.URL.Path)
	endpoint, scoped := strings.CutPrefix(path, "/repos/"+mergewindowtest.Repo+"/")
	if request.Method != http.MethodGet || path == request.URL.Path || !scoped {
		return http.DefaultTransport.RoundTrip(request)
	}
	resource, id, _ := strings.Cut(endpoint, "/")
	if resource == "git" {
		kind, object, _ := strings.Cut(id, "/")
		resource, id = "git/"+kind, object
	}
	left, right, pair := strings.Cut(id, "...")
	switch resource {
	case "compare":
		if request.URL.RawQuery != "per_page=1&page=2" || !pair || !commitid.Valid(left) || !commitid.Valid(right) {
			return http.DefaultTransport.RoundTrip(request)
		}
	case "git/commits", "git/trees":
		if request.URL.RawQuery != "" || !commitid.Valid(id) {
			return http.DefaultTransport.RoundTrip(request)
		}
	default:
		return http.DefaultTransport.RoundTrip(request)
	}
	if g.contentsToken == "" || request.Header.Get("Authorization") != "Bearer "+g.contentsToken {
		return nil, fmt.Errorf("joined-content Git read requires the fixture contents token")
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(request.Context(), "git", args...)
		cmd.Dir, cmd.Env = g.dir, g.env
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("joined-content Git %s: %w", args[0], err)
		}
		return string(out), nil
	}
	var payload any
	switch resource {
	case "compare":
		rawBase, err := git("merge-base", left, right)
		if err != nil {
			return nil, err
		}
		counts, err := git("rev-list", "--left-right", "--count", left+"..."+right)
		if err != nil {
			return nil, err
		}
		sides := strings.Fields(counts)
		if len(sides) != 2 {
			return nil, fmt.Errorf("joined-content Git returned malformed compare counts")
		}
		status := "diverged"
		switch {
		case sides[0] == "0" && sides[1] == "0":
			status = "identical"
		case sides[0] == "0":
			status = "ahead"
		case sides[1] == "0":
			status = "behind"
		}
		g.mu.Lock()
		g.compared[[2]string{left, right}]++
		g.mu.Unlock()
		payload = map[string]any{"status": status, "merge_base_commit": map[string]string{"sha": strings.TrimSpace(rawBase)}}
	case "git/commits":
		raw, err := git("show", "-s", "--format=%H %T %P", id)
		if err != nil {
			return nil, err
		}
		ids := strings.Fields(raw)
		if len(ids) < 2 || ids[0] != id {
			return nil, fmt.Errorf("joined-content Git returned another commit or no tree")
		}
		parents := make([]map[string]string, 0, len(ids)-2)
		for _, sha := range ids[2:] {
			parents = append(parents, map[string]string{"sha": sha})
		}
		payload = map[string]any{"sha": ids[0], "tree": map[string]string{"sha": ids[1]}, "parents": parents}
	case "git/trees":
		raw, err := git("ls-tree", "-z", id)
		if err != nil {
			return nil, err
		}
		entries := make([]map[string]string, 0)
		for row := range strings.SplitSeq(raw, "\x00") {
			if row == "" {
				continue
			}
			metadata, name, ok := strings.Cut(row, "\t")
			fields := strings.Fields(metadata)
			if !ok || len(fields) != 3 {
				return nil, fmt.Errorf("joined-content Git returned a malformed tree entry")
			}
			entries = append(entries, map[string]string{"path": name, "mode": fields[0], "type": fields[1], "sha": fields[2]})
		}
		payload = map[string]any{"sha": id, "truncated": false, "tree": entries}
	}
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(answer).Encode(payload); err != nil {
		return nil, err
	}
	return answer.Result(), nil
}
