package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestReadinessRunAppLookupsHaveABoundAndKeepEveryCause: the CI writer records failing runs of 25
// required checks with no App id, and GitHub's rollup shows none of them, so the read of #7 asks
// GitHub for the App of each run, and GitHub names none. One sweep asks for exactly 20 of them
// (windowReadinessRunAppReads), and the unread cause of #7's head checks counts all 25 runs whose
// App stays unread, the 5 it did not ask for among them. Fails when the read asks for every run,
// stops before the bound, or names only the last lookup that failed.
func TestReadinessRunAppLookupsHaveABoundAndKeepEveryCause(t *testing.T) {
	t.Parallel()
	const checks, lookups = 25, 20
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	var asked atomic.Int64
	fake.app.handle("GET /repos/acme/widgets/check-runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		answerReadinessCheckRun(t, w, 0)
	})
	names := make([]string, checks)
	contexts := make([]any, checks)
	runs := make([]cistore.CheckRunRef, checks)
	for i := range checks {
		names[i] = fmt.Sprintf("check-%02d", i+1)
		contexts[i] = map[string]any{"context": names[i]}
		runs[i] = cistore.CheckRunRef{Name: names[i], ID: uint64(1000 + i), Conclusion: "failure"}
	}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": contexts}}}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.Summary{Kind: "checks", Repo: "acme/widgets", Number: "7", SHA: "head-7", CheckRuns: runs,
		Generation: 1, Failed: cistore.StatusGroup{Count: checks, Checks: names}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
		t.Fatalf("record the %d runs with no App: %v", checks, err)
	}
	before := asked.Load()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the read beside %d runs with no App ended with %v, want it incomplete", checks, err)
	}
	if got := asked.Load() - before; got != lookups {
		t.Errorf("one sweep asked GitHub for the App of %d runs, want %d", got, lookups)
	}
	var cause string
	for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
		if line["repo"] != "acme/widgets" || line["number"] != float64(7) {
			continue
		}
		unread, _ := line["unread"].(map[string]any)
		head, _ := unread["github_readiness_head_checks"].(map[string]any)
		cause, _ = head["cause"].(string)
	}
	if want := fmt.Sprintf("could not read the Apps of %d readiness head check runs, %d of them past the bound of %d lookups a pass",
		checks, checks-lookups, lookups); cause != want {
		t.Errorf("the unread cause of #7's head checks is %q, want %q", cause, want)
	}
}

// TestARunWhoseAppLookupFailedWaitsBeforeTheReaderAsksAgain: the CI writer records failing runs of
// 25 required checks with no App id, and GitHub's rollup shows none of them. GitHub names no App for
// the first 20 runs and names one for the last 5. The first sweep asks for the first 20 and meets
// its bound. The second sweep does not ask again for those 20, whose lookups failed less than 30
// minutes ago (windowReadinessRunAppRetry), so it asks for the last 5, and the unread cause of #7's
// head checks names the 20 that wait. After 30 minutes the third sweep asks for the 20 again. Fails
// when runs whose lookups keep failing take the bound of every sweep from the runs behind them, or
// when a failed lookup is never asked again.
func TestARunWhoseAppLookupFailedWaitsBeforeTheReaderAsksAgain(t *testing.T) {
	t.Parallel()
	const checks, lookups, named = 25, 20, 5
	const retry = 30 * time.Minute // windowReadinessRunAppRetry
	ctx := t.Context()
	clock := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	var asked atomic.Int64
	fake.app.handle("GET /repos/acme/widgets/check-runs/{id}", func(w http.ResponseWriter, req *http.Request) {
		asked.Add(1)
		id, err := strconv.Atoi(req.PathValue("id"))
		if err != nil || id < 1000+checks-named {
			answerReadinessCheckRun(t, w, 0)
			return
		}
		mustEncode(t, w, map[string]any{"id": id, "name": fmt.Sprintf("check-%02d", id-1000+1), "head_sha": strings.Repeat("7", 40),
			"status": "completed", "conclusion": "failure", "app": map[string]any{"id": 15368}})
	})
	names := make([]string, checks)
	contexts := make([]any, checks)
	runs := make([]cistore.CheckRunRef, checks)
	for i := range checks {
		names[i] = fmt.Sprintf("check-%02d", i+1)
		contexts[i] = map[string]any{"context": names[i]}
		runs[i] = cistore.CheckRunRef{Name: names[i], ID: uint64(1000 + i), Conclusion: "failure"}
	}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": contexts}}}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.Summary{Kind: "checks", Repo: "acme/widgets", Number: "7", SHA: "head-7", CheckRuns: runs,
		Generation: 1, Failed: cistore.StatusGroup{Count: checks, Checks: names}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
		t.Fatalf("record the %d runs with no App: %v", checks, err)
	}
	sweep := func(label string, want int) {
		t.Helper()
		before := asked.Load()
		if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
			t.Fatalf("the %s sweep ended with %v, want it incomplete", label, err)
		}
		if got := asked.Load() - before; got != int64(want) {
			t.Errorf("the %s sweep asked GitHub for the App of %d runs, want %d", label, got, want)
		}
	}
	sweep("first", lookups)
	var second logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&second, nil))
	sweep("second", named)
	var cause string
	for _, line := range logtest.JSONLines(t, second.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
		if line["repo"] != "acme/widgets" || line["number"] != float64(7) {
			continue
		}
		unread, _ := line["unread"].(map[string]any)
		head, _ := unread["github_readiness_head_checks"].(map[string]any)
		cause, _ = head["cause"].(string)
	}
	if want := fmt.Sprintf("could not read the Apps of %d readiness head check runs, %d of them whose lookup failed less than %s ago",
		lookups, lookups, retry); cause != want {
		t.Errorf("after the second sweep the unread cause of #7's head checks is %q, want %q", cause, want)
	}
	clock.Advance(retry)
	sweep("third", lookups)
}

// TestAPassLogsEachDistinctCauseOfAnUnreadFact: one pass reads #7 twice. The first read leaves its
// head checks unread on a lookup error, the second on the pass's bound of lookups. The pass's log
// line keeps the second cause and, under github_readiness_head_checks_earlier, the first with its
// error's fields, so the later read does not hide the error. A cause the pass records again with
// the same text adds nothing.
func TestAPassLogsEachDistinctCauseOfAnUnreadFact(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	r := &WindowReconcile{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	var cost windowPassCost
	const fact = "github_readiness_head_checks"
	cost.leftUnreadError("acme/widgets", 7, "could not read the Apps of 3 readiness head check runs", errors.New("lookup failed"), fact)
	cost.leftUnread("acme/widgets", 7, "could not read the Apps of 3 readiness head check runs, 3 of them past the bound of 20 lookups a pass", fact)
	cost.leftUnread("acme/widgets", 7, "could not read the Apps of 3 readiness head check runs, 3 of them past the bound of 20 lookups a pass", fact)
	r.logUnread(&cost)
	lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d unread lines, want 1", len(lines))
	}
	unread, _ := lines[0]["unread"].(map[string]any)
	if got, want := unread[fact], "could not read the Apps of 3 readiness head check runs, 3 of them past the bound of 20 lookups a pass"; got != want {
		t.Errorf("the line's %s is %v, want %q", fact, got, want)
	}
	earlier, _ := unread[fact+"_earlier"].(map[string]any)
	first, _ := earlier["1"].(map[string]any)
	if len(earlier) != 1 || first["cause"] != "could not read the Apps of 3 readiness head check runs" || first["error_types"] == nil {
		t.Errorf("the line keeps %v as the earlier causes, want only the first, with its error's fields", earlier)
	}
}

// TestAPassKeepsEachDistinctErrorOfAnUnreadFactOnce: one pass leaves #7's head checks unread
// twice in a row with the same text and errors of different kinds, then on the bound of lookups,
// and then the same three again. The pass's log line keeps the last cause and, as earlier causes,
// each of the two errors once, oldest first, so an error with the same text does not hide an
// earlier one and a repeated cause does not fill the bounded list. Fails when a cause with the same
// text replaces a different error, or when a cause is kept twice.
func TestAPassKeepsEachDistinctErrorOfAnUnreadFactOnce(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	r := &WindowReconcile{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	var cost windowPassCost
	const fact = "github_readiness_head_checks"
	const looked, bound = "could not read the Apps of 3 readiness head check runs",
		"could not read the Apps of 3 readiness head check runs, 3 of them past the bound of 20 lookups a pass"
	for range 2 {
		for _, err := range []error{errors.New("lookup failed"), fmt.Errorf("lookup failed: %w", context.DeadlineExceeded)} {
			cost.leftUnreadError("acme/widgets", 7, looked, err, fact)
		}
		cost.leftUnread("acme/widgets", 7, bound, fact)
	}
	r.logUnread(&cost)
	lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d unread lines, want 1", len(lines))
	}
	unread, _ := lines[0]["unread"].(map[string]any)
	if got := unread[fact]; got != bound {
		t.Errorf("the line's %s is %v, want %q", fact, got, bound)
	}
	earlier, _ := unread[fact+"_earlier"].(map[string]any)
	first, _ := earlier["1"].(map[string]any)
	second, _ := earlier["2"].(map[string]any)
	if len(earlier) != 2 || first["cause"] != looked || first["sentinels"] != nil ||
		second["cause"] != looked || fmt.Sprint(second["sentinels"]) != "[context.DeadlineExceeded]" {
		t.Errorf("the line keeps %v as the earlier causes, want the plain lookup error and then the deadline error, each once", earlier)
	}
}

// unreadTestRefusal is an error that names GitHub's HTTP status in its log fields, as a refusal of
// GitHub's API does.
type unreadTestRefusal int

func (s unreadTestRefusal) Error() string { return fmt.Sprintf("GitHub answered %d", int(s)) }

func (s unreadTestRefusal) RefusalLogFields() []any { return []any{"github_status", int(s)} }

// TestAJoinedErrorKeepsTheFieldsOfEachPart: the lookups of two runs' Apps fail, the first with a
// 500 and the second with a 502, and the pass leaves #7's head checks unread with both errors
// joined. The pass's log line names the 502 as the cause and the 500 as the earlier cause. Fails
// when the line names only the first status of the joined error.
func TestAJoinedErrorKeepsTheFieldsOfEachPart(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	r := &WindowReconcile{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	var cost windowPassCost
	const fact = "github_readiness_head_checks"
	err := errors.Join(fmt.Errorf("read the App of check run 1: %w", unreadTestRefusal(500)),
		fmt.Errorf("read the App of check run 2: %w", unreadTestRefusal(502)))
	cost.leftUnreadError("acme/widgets", 7, "could not read the Apps of 2 readiness head check runs", err, fact)
	r.logUnread(&cost)
	lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread"))
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d unread lines, want 1", len(lines))
	}
	unread, _ := lines[0]["unread"].(map[string]any)
	cause, _ := unread[fact].(map[string]any)
	earlier, _ := unread[fact+"_earlier"].(map[string]any)
	first, _ := earlier["1"].(map[string]any)
	if cause["github_status"] != float64(502) || len(earlier) != 1 || first["github_status"] != float64(500) {
		t.Errorf("the line names %v as the cause and %v as the earlier causes, want the 502 and then only the 500", cause, earlier)
	}
}
