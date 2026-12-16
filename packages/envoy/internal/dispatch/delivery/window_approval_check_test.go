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

// runIgnoringTheFilter is run, a namedCheckRun, which GitHub answers whatever the read's run
// filter names.
func runIgnoringTheFilter(run map[string]any) map[string]any {
	run["filterIgnored"] = true
	return run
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
// (checkName), and of each the runs its CheckRunFilter selects by their name (checkName), each
// with its name. A suite or run fixture marked filterIgnored is answered whatever the filter says,
// as one GitHub did not filter out. The fixture's own keys, which name no field the query asks
// for, are left out.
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
				if run["filterIgnored"] != true && runFilter.named && run["name"] != runFilter.name {
					continue
				}
				delete(run, "filterIgnored")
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
// records one with windowTestApprovalCheck configured (Intake.route), where GitHub's answer for the
// head is the settlement's (settledGitHub): ci-ok and CodeQL passed, as windowGreenRecord has them,
// and run of the approval check's name concluded conclusion, "" for a run still in progress.
func recordApprovalSettlement(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string, run uint64, conclusion string) {
	t.Helper()
	s := cistore.SummaryOf(windowGreenRecord)
	s.CheckRuns = append(s.CheckRuns, cistore.CheckRunRef{Name: windowTestApprovalCheck.Name, ID: run, Conclusion: conclusion})
	s.Repo, s.Number, s.SHA, s.Generation = "acme/widgets", strconv.Itoa(number), head, run
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, err := recordWindowFields(ctx, pool, settledGitHub(t, s), []string{"acme/widgets"}, windowTestApprovalCheck, flatPayload(fields)); err != nil {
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
//   - The selection: with no approval check configured the reconcile asks the plain selection
//     alone (windowPullSelection), and with one the runs' filter names the check as a GraphQL
//     string, however it is spelled.
//   - The trusted App's success at the head counts, and #7 is ready on it; a run of another name
//     in the same suite, with a greater id, is no run of the check.
//   - A run of another name in the trusted App's suite with a greater id, the window's own
//     merge-window, which GitHub answers although the read's run filter names the check, counts
//     for nothing: #7 has no run of the approval check.
//   - A run of the same name by another App, which GitHub answers although the read's filter names
//     the trusted App, counts for nothing: #7 has no run of the approval check.
//   - A run whose commit is an older head counts for nothing either.
//   - A pull request whose only approval is the check, #8, which the list of open pull requests
//     does not record, since no review approves it, is read because its head's checks name a run
//     of the check, and the snapshot holds it, ready.
//   - Another App's run that the head's checks named before the first complete read, when no
//     settlement asks a read, is unread only until one read: the read raises the ids answered past
//     it, and #7 is ready on the trusted App's run.
//   - The event: a settlement that says run 701 completed, where the stored read holds it still
//     running, leaves the check unread until the direct read it asks for, which makes #7 ready at
//     that refresh; a second settlement of the same run asks none; a newer run id, another App's
//     that the filtered read never returns, asks one; and a second settlement of that one asks
//     none.
//   - A run two reads stored running: while the listener's CI record holds the trusted App's run
//     701 in progress, two complete passes store it running, and the second finds the head's
//     checks naming it before it began; the settlement of 701's completion still asks a read, and
//     the refresh reads #7 directly once and makes it ready on 701.
//   - A newer run: after a read stored run 701's success, the trusted App's run 702 fails at the
//     same head. Its settlement leaves #7's check unread, not ready on 701, before any read; a
//     refresh whose direct read GitHub refuses ends the ask and leaves the check unread, and a
//     second refresh reads nothing; the complete pass's read of run 702 makes #7 not ready on its
//     failure.
//   - A changed conclusion: after a read stored run 801's success for #8, whose only approval is
//     the check, the trusted App changes run 801 to failure at the same head, as GitHub lets the
//     App that made a run change its conclusion. Its settlement leaves #8 not ready, before any
//     read, and the complete pass reads run 801's failure.
//   - Another App's newer run of the check's name: after a read stored run 701's success, another
//     App's run 705 of that name settles at the same head, and the read it asks answers it. The
//     trusted App then changes run 701 to failure, which the CI record, keeping the newest run id
//     of each name, does not show: a refresh reads nothing and #7 stays ready on 701's success,
//     and the next complete pass reads the failure. The bound is that one complete pass.
//   - The same where the check is the only approval: #8, which has no approving review, so the
//     list of open pull requests does not read it, keeps run 801's success through another App's
//     run 805 and through a refresh after the trusted App changes 801 to failure, and the next
//     complete pass reads it for the run of the check's name the stored read does not hold
//     (readRetained) and reads the failure. The bound holds there too.
//   - Review mode: once the rules no longer require the check, the snapshot holds every pull
//     request as with no approval check configured, a mark of an unread approval check included,
//     and the window gives every head the same verdict.
//
// Negative control: a loader that takes the run's App from the setting rather than from GitHub's
// answer makes #7 ready on the other App's run, and one that takes the run's head from headRefOid
// rather than from the run's commit makes it ready on the run at the older head. A selection that
// filters the suites by the check's name, which GitHub reads as the suite's own name, finds no
// run of the check at all: #7 is not ready on the trusted App's success, and #8 is no subject. A
// read that takes a run of any name makes #7 ready on merge-window's run. A loader that takes the
// stored read whatever the head's checks name makes #7 ready on run 701 after run 702's settlement,
// and still running after the settlement that says run 701 completed; a refresh that ends the ask
// of a failed read without the unread mark leaves #7 ready on run 701; a read that leaves the mark
// keeps #7 unread after the read of run 702; a read that raises no answered id leaves #7 unread
// on the other App's run; a read that raises approval_check_asked, the asks' id, rather than
// approval_check_answered stops the ask of run 701's completion after two passes read it running:
// the refresh does not read #7; and a complete pass that skips another App's run a read has
// answered leaves #8 ready on run 801's success after the trusted App changed it to failure.
func TestWindowReadsTheApprovalCheckOfTheTrustedApp(t *testing.T) {
	t.Parallel()
	check := windowTestApprovalCheck
	noRun := mergewindow.Readiness{Reason: "no run of the approval check legion-approval by App 4242 at head-7"}

	t.Run("the selection", func(t *testing.T) {
		t.Parallel()
		if got := NewWindowReconcile(nil, nil, []string{"acme/widgets"}, nil).selection; got != windowPullSelection {
			t.Errorf("the selection with no approval check = %s, want windowPullSelection", got)
		}
		if got := NewWindowReconcile(nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(mergewindow.ApprovalCheck{}).selection; got != windowPullSelection {
			t.Errorf("the selection with an empty approval check = %s, want windowPullSelection", got)
		}
		odd := mergewindow.ApprovalCheck{Name: `legion "approval" \ check`, AppID: 4242}
		selection := NewWindowReconcile(nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(odd).selection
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
			name:      "a run of another name the filter left in counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-7", runIgnoringTheFilter(namedCheckRun(mergewindow.CheckRunName, 799, "success"))),
			readiness: noRun,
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
		recordApprovalSettlement(t, ctx, r.pool, 8, "head-8", 801, "success")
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

	// answer is #7 at head-7 as GitHub answers it, its approval check the trusted App's run, and
	// passed, ready and unread are #7's approval check and readiness in check mode where run 701
	// passed and where the check is unread.
	answer := func(run map[string]any) map[string]any {
		pull := windowTestPull(7, "main")
		pull["approvalCheck"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", run))
		return pull
	}
	passed := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
	ready := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7", Since: windowTestApprovalCompleted}
	unread := mergewindow.Readiness{Unread: "the approval check of #7 at head-7"}
	directReadsOf := func(fake *windowTestGitHub) int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.directReads
	}

	t.Run("a run of another App the head's checks named before the first read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		// No complete read has given the repository's rules yet, so the settlement asks no read.
		recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", 702, "success")
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, "success"))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 7, passed, ready)
	})

	t.Run("a settlement asks one direct read of each new run", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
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
		// record records a settlement of run completed at head-7 and answers the direct reads before
		// it; refresh refreshes and fails the test unless it read #7 directly reads times since before.
		record := func(run uint64) int {
			t.Helper()
			before := directReadsOf(fake)
			recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", run, "success")
			return before
		}
		refresh := func(step string, before, reads int) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: Refresh: %v", step, err)
			}
			if got := directReadsOf(fake) - before; got != reads {
				t.Fatalf("%s: the refresh read #7 directly %d times, want %d", step, got, reads)
			}
		}
		// The settlement says run 701 completed, where the stored read holds it still running.
		before := record(701)
		requireApprovalCheck(t, "after run 701's settlement, before the read", r, 7, nil, unread)
		refresh("run 701 settles completed", before, 1)
		requireApprovalCheck(t, "after run 701's settlement", r, 7, passed, ready)
		refresh("run 701 settles again", record(701), 0)
		refresh("run 702, another App's, settles", record(702), 1)
		requireApprovalCheck(t, "after run 702's settlement", r, 7, passed, ready)
		refresh("run 702 settles again", record(702), 0)
	})

	t.Run("the completion of a run two reads stored running asks a read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		// record is the listener's CI record of head-7 holding ci-ok's and CodeQL's passed runs and
		// the approval check's run 701, in progress where conclusion is "", keyed by its name alone.
		record := func(generation uint64, conclusion string) cistore.State {
			checks := maps.Clone(windowGreenRecord.Checks)
			status := "completed"
			if conclusion == "" {
				status = "in_progress"
			}
			checks[check.Name] = cistore.Check{Name: check.Name, CheckRunID: 701, Status: status, Conclusion: conclusion}
			return cistore.State{Generation: generation, Checks: checks}
		}
		ci := fake.ci.(*windowTestCI)
		ci.set(record(2, ""), true, nil)
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		running := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701}
		stillRunning := mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"}
		// The first pass writes the head's checks with run 701 running after its read, and the
		// second reads #7 over that row.
		for _, step := range []string{"the first pass", "the second pass"} {
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
			requireApprovalCheck(t, "after "+step, r, 7, running, stillRunning)
		}

		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		ci.set(record(3, "success"), true, nil)
		before := directReadsOf(fake)
		recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", 701, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 701's completion read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after run 701's completion", r, 7, passed, ready)
	})

	t.Run("another App's newer run of the check's name hides the trusted App's change until the next complete pass", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		succeeded := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{succeeded}, succeeded
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		// Another App's run 705 of the check's name settles at head-7. GitHub's filtered read
		// answers the trusted App's run 701 alone, and the read answers 705.
		before := directReadsOf(fake)
		recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", 705, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 705's settlement: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 705's settlement read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 705", r, 7, passed, ready)

		// The trusted App changes run 701 to failure. The CI record keeps the newest run id of
		// each name, 705, so it drops the change and no settlement names it.
		failed := answer(approvalCheckRun(701, "failure"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{failed}, failed
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 701's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 701's change read #7 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 701's change, before the complete pass", r, 7, passed, ready)

		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("where the check is the only approval, another App's newer run hides the trusted App's change until the next complete pass", func(t *testing.T) {
		// #7 has an approving review, so every complete pass reads it from the list of open pull
		// requests. #8 has none: in check mode the check is its only approval, and the list does not
		// read it. Only the complete pass's read of each pull request whose head's checks name a run
		// of the check's name that the stored read does not hold (readRetained) reads it again, so
		// that read alone keeps the bound of one complete pass for it.
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		recordApprovalSettlement(t, ctx, r.pool, 8, "head-8", 801, "success")
		only := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		passed8 := &mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
		ready8 := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, only("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801", r, 8, passed8, ready8)

		// Another App's run 805 of the check's name settles at head-8, and the read it asks answers
		// it. GitHub lists run 805 for the head from then on, to the reconcile's reads too.
		before := directReadsOf(fake)
		settled := maps.Clone(windowGreenRecord.Checks)
		settled[check.Name] = cistore.Check{Name: check.Name, CheckRunID: 805, Status: "completed", Conclusion: "success"}
		fake.ci.(*windowTestCI).set(cistore.State{Generation: 2, Checks: settled}, true, nil)
		recordApprovalSettlement(t, ctx, r.pool, 8, "head-8", 805, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 805's settlement: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 805's settlement read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 805", r, 8, passed8, ready8)

		// The trusted App changes run 801 to failure. GitHub's listing keeps run 805 as the name's
		// newest run, so no settlement names the change.
		fake.mu.Lock()
		fake.direct[8] = only("failure")
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 801's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 801's change read #8 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 801's change, before the complete pass", r, 8, passed8, ready8)

		before = directReadsOf(fake)
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the next complete pass read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
	})

	t.Run("a newer run of the trusted App at the same head", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, "success"))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		// The trusted App posts run 702 at head-7, and it fails.
		failed := answer(approvalCheckRun(702, "failure"))
		recordApprovalSettlement(t, ctx, r.pool, 7, "head-7", 702, "failure")
		requireApprovalCheck(t, "after run 702's settlement, before any read", r, 7, nil, unread)

		fake.mu.Lock()
		fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{failed}, failed, true
		fake.mu.Unlock()
		before := directReadsOf(fake)
		if err := r.Refresh(ctx); err == nil {
			t.Fatal("a refresh whose direct read GitHub refused returned no error")
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the refused refresh", r, 7, nil, unread)
		var asked *time.Time
		if err := r.pool.QueryRow(ctx, `select approval_check_asked_at from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&asked); err != nil {
			t.Fatal(err)
		}
		if asked != nil {
			t.Fatalf("the refused refresh left the ask of #7 due, asked at %s: want it ended", asked)
		}
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the second refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the second refresh read #7 directly %d times, want none: the complete pass reads it", got)
		}
		requireApprovalCheck(t, "after the second refresh", r, 7, nil, unread)

		fake.mu.Lock()
		fake.directRefused = false
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 702", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 702, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("the trusted App's run changes its conclusion at the same head", func(t *testing.T) {
		// The App that made a check run can change its conclusion (GitHub's update of a check run,
		// PATCH /repos/{owner}/{repo}/check-runs/{check_run_id}), and the listener's CI record takes a
		// later observation of the same run over the earlier one (cistore's applyCheckRun). #8's only
		// approval is the check, so the list of open pull requests does not read it again. After a
		// read stored run 801's success, the App changes run 801 to failure: no passing run of the
		// check stands at the head, so #8 is not ready on the success the read stored, and the next
		// complete pass reads the failure.
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		recordApprovalSettlement(t, ctx, r.pool, 8, "head-8", 801, "success")
		answer := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, answer("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801's success", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})

		// The App changes run 801 to failure, and the CI record's next generation settles it.
		fake.mu.Lock()
		fake.direct[8] = answer("failure")
		fake.mu.Unlock()
		s := cistore.SummaryOf(windowGreenRecord)
		s.CheckRuns = append(s.CheckRuns, cistore.CheckRunRef{Name: check.Name, ID: 801, Conclusion: "failure"})
		s.Repo, s.Number, s.SHA, s.Generation = "acme/widgets", "8", "head-8", 802
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := recordWindowFields(ctx, r.pool, settledGitHub(t, s), []string{"acme/widgets"}, check, flatPayload(fields)); err != nil {
			t.Fatalf("record the settlement %s: %v", raw, err)
		}
		snapshot, p := approvalCheckPull(t, r, 8)
		if ready := mergewindow.Ready(p, snapshot.RequiredChecks, snapshot.ApprovalCheck); ready.Ready {
			t.Fatalf("after run 801's failure settled, before any read: #8 is %+v, ready on the success its run no longer holds", ready)
		}
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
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
		without, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		with, err := windowAttributor().WithApprovalCheck(check).LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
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
