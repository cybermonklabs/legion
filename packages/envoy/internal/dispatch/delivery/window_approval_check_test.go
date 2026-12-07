package delivery

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowTestApprovalCheck is the deployment's approval check these tests configure: a run named
// legion-approval by App 4242, which the branch rules of newApprovalCheckReconcile require.
var windowTestApprovalCheck = mergewindow.ApprovalCheck{Name: "legion-approval", AppID: 4242}

// windowTestApprovalCompleted is when each completed run of the approval check these tests answer
// completed.
var windowTestApprovalCompleted = time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC)

// approvalCheckAnswer is GitHub's answer to windowApprovalCheckSelection for a pull request whose
// head branch's last commit is commit, holding suites.
func approvalCheckAnswer(commit string, suites ...any) map[string]any {
	return map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": commit,
		"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": suites}}}}}
}

// windowTestSuiteName is GitHub's own name of each check suite of these tests' fixtures, which
// CheckSuiteFilter.checkName selects suites by (windowApprovalCheckAnswered): the name of no run
// in it, the approval check's included, as GitHub answers on cybermonklabs/legion.
const windowTestSuiteName = "Approvals"

// approvalCheckSuite is a check suite of an approvalCheckAnswer, named windowTestSuiteName: GitHub
// names app as its App and commit as its commit, and it holds runs.
func approvalCheckSuite(app int64, commit string, runs ...any) map[string]any {
	return map[string]any{"suiteName": windowTestSuiteName, "app": map[string]any{"databaseId": app}, "commit": map[string]any{"oid": commit},
		"checkRuns": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": runs}}
}

// approvalCheckSuiteIgnoringTheFilter is approvalCheckSuite, which GitHub answers whatever the
// read's suite filter names.
func approvalCheckSuiteIgnoringTheFilter(app int64, commit string, runs ...any) map[string]any {
	suite := approvalCheckSuite(app, commit, runs...)
	suite["filterIgnored"] = true
	return suite
}

// approvalCheckRun is a run of the approval check in an approvalCheckSuite (namedCheckRun).
func approvalCheckRun(id int64, conclusion string) map[string]any {
	return namedCheckRun(windowTestApprovalCheck.Name, id, conclusion)
}

// namedCheckRun is a run named name in an approvalCheckSuite, id, still in progress where
// conclusion is "", and otherwise completed at windowTestApprovalCompleted with conclusion, as
// GitHub's GraphQL spells the word.
func namedCheckRun(name string, id int64, conclusion string) map[string]any {
	if conclusion == "" {
		return map[string]any{"name": name, "databaseId": id, "status": "IN_PROGRESS", "conclusion": nil, "completedAt": nil}
	}
	return map[string]any{"name": name, "databaseId": id, "status": "COMPLETED", "conclusion": strings.ToUpper(conclusion),
		"completedAt": windowTestApprovalCompleted.Format(time.RFC3339)}
}

// windowApprovalCheckAnswered is check, a pull request's approval check fixture, as GitHub answers
// query, which windowTestGitHub's reads answer with (windowWritersPull): of each commit's suites,
// those its CheckSuiteFilter selects, by their App (appId) and by GitHub's own name of the suite
// (checkName), and of each the runs its CheckRunFilter selects by their name (checkName). A suite
// fixture marked filterIgnored is answered whatever the suite filter says, as a suite GitHub did
// not filter out. The fixture's own keys, which name no field the query asks for, are left out.
func windowApprovalCheckAnswered(query string, check map[string]any) map[string]any {
	suiteFilter, runFilter := windowTestQueryFilter(query, "checkSuites("), windowTestQueryFilter(query, "checkRuns(")
	nodes := []any{}
	for _, node := range check["nodes"].([]any) {
		commit := node.(map[string]any)["commit"].(map[string]any)
		suites := commit["checkSuites"].(map[string]any)
		kept := []any{}
		for _, s := range suites["nodes"].([]any) {
			suite := s.(map[string]any)
			app := suite["app"].(map[string]any)["databaseId"]
			if suite["filterIgnored"] != true && (suiteFilter.app && app != suiteFilter.appID || suiteFilter.named && suite["suiteName"] != suiteFilter.name) {
				continue
			}
			runs := suite["checkRuns"].(map[string]any)
			answeredRuns := []any{}
			for _, r := range runs["nodes"].([]any) {
				run := maps.Clone(r.(map[string]any))
				if runFilter.named && run["name"] != runFilter.name {
					continue
				}
				delete(run, "name")
				answeredRuns = append(answeredRuns, run)
			}
			answered := maps.Clone(suite)
			delete(answered, "suiteName")
			delete(answered, "filterIgnored")
			answered["checkRuns"] = map[string]any{"pageInfo": runs["pageInfo"], "nodes": answeredRuns}
			kept = append(kept, answered)
		}
		nodes = append(nodes, map[string]any{"commit": map[string]any{"oid": commit["oid"],
			"checkSuites": map[string]any{"pageInfo": suites["pageInfo"], "nodes": kept}}})
	}
	return map[string]any{"nodes": nodes}
}

// windowTestFilter is the filterBy of a connection a query asks for: the App id and the name it
// selects by, each where it names one.
type windowTestFilter struct {
	appID int64
	app   bool
	name  string
	named bool
}

var (
	windowTestAppIDArgument = regexp.MustCompile(`appId:(\d+)`)
	windowTestNameArgument  = regexp.MustCompile(`checkName:("(?:[^"\\]|\\.)*")`)
)

// windowTestQueryFilter is the filter of the first connection query opens with field, such as
// "checkSuites(", its name read as the GraphQL string it is.
func windowTestQueryFilter(query, field string) windowTestFilter {
	var f windowTestFilter
	_, arguments, found := strings.Cut(query, field)
	if !found {
		return f
	}
	arguments, _, _ = strings.Cut(arguments, ")")
	if m := windowTestAppIDArgument.FindStringSubmatch(arguments); m != nil {
		id, err := strconv.ParseInt(m[1], 10, 64)
		f.appID, f.app = id, err == nil
	}
	if m := windowTestNameArgument.FindStringSubmatch(arguments); m != nil {
		f.named = json.Unmarshal([]byte(m[1]), &f.name) == nil
	}
	return f
}

// newApprovalCheckReconcile is newWindowTestReconcile's reconcile, with windowTestApprovalCheck
// configured and branch rules that require it beside ci-ok and CodeQL, so acme/widgets is in check
// mode from the first complete read.
func newApprovalCheckReconcile(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithApprovalCheck(windowTestApprovalCheck)
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": "ci-ok"}, map[string]any{"context": windowTestApprovalCheck.Name}}}},
			map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		})
	})
	return r, fake
}

// approvalCheckPull is the snapshot the evaluator loads of acme/widgets with
// windowTestApprovalCheck configured, and #number in it.
func approvalCheckPull(t *testing.T, r *WindowReconcile, number int) (mergewindow.Snapshot, mergewindow.PullRequest) {
	t.Helper()
	s, err := windowAttributor().WithApprovalCheck(windowTestApprovalCheck).LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	for _, p := range s.PullRequests {
		if p.Number == number {
			return s, p
		}
	}
	t.Fatalf("the snapshot holds no #%d: %+v", number, s.PullRequests)
	return s, mergewindow.PullRequest{}
}

// requireApprovalCheck fails the test where #number of the snapshot the evaluator loads holds
// another approval check than want or is judged otherwise than readiness in check mode.
func requireApprovalCheck(t *testing.T, step string, r *WindowReconcile, number int, want *mergewindow.ApprovalCheckRun, readiness mergewindow.Readiness) {
	t.Helper()
	s, p := approvalCheckPull(t, r, number)
	got := p.ApprovalCheck
	same := got == nil && want == nil || got != nil && want != nil && got.Head == want.Head && got.AppID == want.AppID &&
		got.ID == want.ID && got.Conclusion == want.Conclusion && got.CompletedAt.Equal(want.CompletedAt)
	if !same {
		t.Fatalf("%s: #%d's approval check = %+v, want %+v", step, number, got, want)
	}
	ready := mergewindow.Ready(p, s.RequiredChecks, s.ApprovalCheck)
	if ready.Ready != readiness.Ready || ready.Basis != readiness.Basis || ready.Reason != readiness.Reason ||
		ready.Unread != readiness.Unread || !ready.Since.Equal(readiness.Since) {
		t.Fatalf("%s: #%d is %+v in check mode, want %+v", step, number, ready, readiness)
	}
}

// recordApprovalSettlement records the settlement of acme/widgets#number at head, as the intake
// records one with windowTestApprovalCheck configured (Intake.route): ci-ok and CodeQL passed, as
// windowGreenRecord has them, and run of the approval check's name concluded success. The CI
// record keys the run by its name and names no App.
func recordApprovalSettlement(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string, run uint64) {
	t.Helper()
	s := cistore.SummaryOf(windowGreenRecord)
	s.CheckRuns = append(s.CheckRuns, cistore.CheckRunRef{Name: windowTestApprovalCheck.Name, ID: run, Conclusion: "success"})
	s.Repo, s.Number, s.SHA, s.Generation = "acme/widgets", strconv.Itoa(number), head, run
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, err := recordWindowFields(ctx, pool, []string{"acme/widgets"}, windowTestApprovalCheck, flatPayload(fields), fields); err != nil {
		t.Fatalf("record the settlement %s: %v", raw, err)
	}
}

// In a repository whose rules require the approval check, the window takes approval from GitHub's
// check run of the configured App at the pull request's head, which the reconcile reads in the
// fields of the pull request's reviews, stores with its other facts, and the evaluator's snapshot
// loads. #7 carries alice's approving review in every row, which in check mode is no approval.
// The fake GitHub answers each read's filters as GitHub does (windowApprovalCheckAnswered): it
// selects suites by their App and by GitHub's own name of the suite, which is not the check's, and
// runs by their name.
//
//   - The selection: with no approval check configured the reconcile asks GitHub what it asked
//     before, byte for byte, and with one the runs' filter names the check as a GraphQL string,
//     however it is spelled.
//   - The trusted App's success at the head counts, and #7 is ready on it; a run of another name
//     in the same suite, with a greater id, is no run of the check.
//   - A run of the same name by another App, which GitHub answers although the read's filter names
//     the trusted App, counts for nothing: #7 has no run of the approval check.
//   - A run whose commit is an older head counts for nothing either.
//   - A pull request whose only approval is the check, #8, which the list of open pull requests
//     does not record, since no review approves it, is read because its head's checks name a run
//     of the check, and the snapshot holds it, ready.
//   - The event: a settlement that names a run of the check the stored read does not hold
//     completed asks one direct read, which makes #7 ready at that refresh; a second settlement of
//     the same run asks none; a newer run id, another App's that the filtered read never returns,
//     asks one; and a second settlement of that one asks none.
//   - Review mode: once the rules no longer require the check, the snapshot holds every pull
//     request as with no approval check configured, a mark of an unread approval check included,
//     and the window gives every head the same verdict.
//
// Negative control: a loader that takes the run's App from the setting rather than from GitHub's
// answer makes #7 ready on the other App's run, and one that takes the run's head from headRefOid
// rather than from the run's commit makes it ready on the run at the older head. A selection that
// filters the suites by the check's name, which GitHub reads as the suite's own name, finds no
// run of the check at all: #7 is not ready on the trusted App's success, and #8 is no subject.
func TestWindowReadsTheApprovalCheckOfTheTrustedApp(t *testing.T) {
	t.Parallel()
	check := windowTestApprovalCheck
	noRun := mergewindow.Readiness{Reason: "no run of the approval check legion-approval by App 4242 at head-7"}

	t.Run("the selection", func(t *testing.T) {
		t.Parallel()
		if got := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).selection; got != windowPullSelection {
			t.Errorf("the selection with no approval check = %s, want windowPullSelection", got)
		}
		if got := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(mergewindow.ApprovalCheck{}).selection; got != windowPullSelection {
			t.Errorf("the selection with an empty approval check = %s, want windowPullSelection", got)
		}
		odd := mergewindow.ApprovalCheck{Name: `legion "approval" \ check`, AppID: 4242}
		selection := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(odd).selection
		if runs := windowTestQueryFilter(selection, "checkRuns("); !runs.named || runs.name != odd.Name {
			t.Errorf("the runs' filter of the selection with %q names %q, want that name as a GraphQL string: %s", odd.Name, runs.name, selection)
		}
	})

	for _, row := range []struct {
		name      string
		suite     map[string]any
		want      *mergewindow.ApprovalCheckRun
		readiness mergewindow.Readiness
	}{
		{
			name:  "the trusted App's success at the head counts",
			suite: approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success"), namedCheckRun("lint", 799, "success")),
			want:  &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			readiness: mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7",
				Since: windowTestApprovalCompleted},
		},
		{
			name:      "a run of another App the filter left in counts for nothing",
			suite:     approvalCheckSuiteIgnoringTheFilter(9999, "head-7", approvalCheckRun(702, "success")),
			readiness: noRun,
		},
		{
			name:      "a run at an older head counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-6", approvalCheckRun(703, "success")),
			readiness: noRun,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newApprovalCheckReconcile(t)
			pull := windowTestPull(7, "main")
			pull["approvalCheck"] = approvalCheckAnswer("head-7", row.suite)
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			requireApprovalCheck(t, "after the pass", r, 7, row.want, row.readiness)
		})
	}

	t.Run("a pull request whose only approval is the check", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		recordApprovalSettlement(t, ctx, r.pool, 8, "head-8", 801)
		pull := windowTestPull(8, "main")
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, "success")))
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, pull
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})
	})

	t.Run("a settlement asks one direct read of each new run", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		answer := func(run map[string]any) map[string]any {
			pull := windowTestPull(7, "main")
			pull["approvalCheck"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", run))
			return pull
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "while run 701 is in progress", r, 7, &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701},
			mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"})

		// GitHub completes run 701, and its filtered read returns it alone, whatever the settlements
		// name.
		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		directReads := func() int {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			return fake.directReads
		}
		settle := func(step string, run uint64, reads int) {
			t.Helper()
			before := directReads()
			recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", run)
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: Refresh: %v", step, err)
			}
			if got := directReads() - before; got != reads {
				t.Fatalf("%s: the refresh read #7 directly %d times, want %d", step, got, reads)
			}
		}
		passed := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
		ready := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7", Since: windowTestApprovalCompleted}
		settle("run 701 settles completed", 701, 1)
		requireApprovalCheck(t, "after run 701's settlement", r, 7, passed, ready)
		settle("run 701 settles again", 701, 0)
		settle("run 702, another App's, settles", 702, 1)
		requireApprovalCheck(t, "after run 702's settlement", r, 7, passed, ready)
		settle("run 702 settles again", 702, 0)
	})

	t.Run("review mode reads none of it", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		pull := windowTestPull(7, "main")
		pull["approvalCheck"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success")))
		fake.mu.Lock()
		fake.pulls = []map[string]any{pull}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if _, err := r.pool.Exec(ctx, `update merge_window_repositories set required_checks = '{CodeQL,ci-ok}' where repo = 'acme/widgets'`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number = 7`,
			mergewindow.UnreadApprovalCheck); err != nil {
			t.Fatal(err)
		}
		without, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		with, err := windowAttributor().WithApprovalCheck(check).LoadWindowSnapshot(ctx, r.pool, "acme/widgets", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(with.PullRequests, without.PullRequests) || len(with.PullRequests) != 1 {
			t.Fatalf("review mode with an approval check holds %+v, want what it holds with none, %+v", with.PullRequests, without.PullRequests)
		}
		requireVerdicts(t, "review mode with an approval check", windowVerdictsBy(t, ctx, r.pool, windowAttributor().WithApprovalCheck(check)),
			windowVerdictsBy(t, ctx, r.pool, windowAttributor()))
	})
}
