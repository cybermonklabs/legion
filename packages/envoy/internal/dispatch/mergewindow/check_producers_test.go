package mergewindow_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The window takes a required check that the rules pin to an App only from that App's check run
// (spec, "Producers"), by its own rule and by the bot's strict rule, which it applies where the
// bot's mode judges head checks (Snapshot.BotHeadChecks). The rows are those of the bot's
// TestMergeBotReadyRequiresEveryProducerOfAName: the rules pin lint to GitHub Actions, so a commit
// status of lint, or a run of it by another App, counts for nothing, and a required check that no
// rule pins counts from every producer of its name, as GitHub counts it. The window's own rule
// passes a skipped or a neutral run, as GitHub does; the strict rule does not.
func TestMergeWindowReadyTakesARequiredCheckOnlyFromItsApp(t *testing.T) {
	t.Parallel()
	const actions, other = "15368", "5341240"
	run := func(name, app, conclusion string) cistore.Check {
		return cistore.Check{Name: name, AppID: app, Status: "completed", Conclusion: conclusion}
	}
	lint := func(app, conclusion string) []cistore.Check { return []cistore.Check{run("lint", app, conclusion)} }
	for _, tc := range []struct {
		name           string
		runs           []cistore.Check // the head's check runs beside ci-ok
		context, state string          // the head's one commit status
		unpinned       string          // a required check beside lint that no rule pins, "" for none
		window, strict string          // the check each rule names as not passed, "" where #1 is ready
	}{
		{name: "lint success beside pending lint status", runs: lint(actions, "success"), context: "lint", state: "pending"},
		{name: "lint success beside failed lint status", runs: lint(actions, "success"), context: "lint", state: "failure"},
		{name: "skipped required run beside successful status", runs: lint(actions, "skipped"), context: "lint", state: "success", strict: "lint"},
		{name: "neutral required run beside successful status", runs: lint(actions, "neutral"), context: "lint", state: "success", strict: "lint"},
		{name: "distinct successful names remain ready", runs: lint(actions, "success"), context: "legacy", state: "success"},
		{name: "distinct pending status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "pending"},
		{name: "distinct failed status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "failure"},
		{name: "same-name successes remain ready", runs: lint(actions, "success"), context: "lint", state: "success"},
		{name: "only a lint status passes", context: "lint", state: "success", window: "lint", strict: "lint"},
		{name: "only another App's lint run passes", runs: lint(other, "success"), context: "legacy", state: "success", window: "lint", strict: "lint"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actions, "success"), context: "legacy", state: "success", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actions, "success"), run("legacy", actions, "success")), context: "legacy", state: "failure", unpinned: "legacy",
			window: "legacy", strict: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			head := h.Commit(h.Origin.SHA("main"), "p edits p", map[string]string{"p.txt": "p\n"})
			h.Issue("ACME-1", "ACME", 2, "M")
			h.Open(1, "ACME-1", head, "b1", "main")
			h.Approve(1, head)
			h.Settle(1, head)
			h.Reconcile()
			// The ruleset's checks, with lint from Actions alone.
			required := []string{"lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
				required, `{"lint": [`+actions+`]}`, mergewindowtest.Repo)
			state, present, err := h.CI.Head(t.Context(), "o", "r", "1", head)
			if err != nil || !present {
				t.Fatalf("initial CI record: present=%v, err=%v", present, err)
			}
			state.Number = "1"
			// Each of the row's runs gets an id above every run the record held.
			ids := cistore.Check{CheckRunID: 10}
			for _, check := range tc.runs {
				ids.CheckRunID++
				check.CheckRunID = ids.CheckRunID
				state.Checks[check.Name] = check
			}
			state.Statuses = map[string]cistore.Status{tc.context: {
				Context: tc.context, State: tc.state, CreatedAt: h.Clock.Now().UTC().Format(time.RFC3339Nano),
			}}
			state.Generation++
			body, err := json.Marshal(cistore.SummaryOf(state))
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			h.Deliver(payload)

			attributor := delivery.NewAttributor()
			var strict bool
			h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				s, err := attributor.LoadWindowSnapshot(ctx, h.Store.Pool, repo, now)
				s.BotHeadChecks = strict
				return s, err
			}
			var snapshots []mergewindow.Snapshot
			var evaluations []mergewindow.Evaluation
			h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				snapshots, evaluations = append(snapshots, s), append(evaluations, e)
			}
			for _, rule := range []struct {
				strict bool
				name   string
				check  string
			}{{false, "the window's rule", tc.window}, {true, "the bot's strict rule", tc.strict}} {
				strict = rule.strict
				h.Pass()
				if len(evaluations) == 0 || snapshots[len(snapshots)-1].BotHeadChecks != rule.strict {
					t.Fatalf("no pass judged the repository by %s: %d evaluations", rule.name, len(evaluations))
				}
				s, e := snapshots[len(snapshots)-1], evaluations[len(evaluations)-1]
				if len(s.PullRequests) != 1 || len(s.Rules.CheckApps) != 1 || len(s.Rules.CheckApps["lint"]) != 1 || s.Rules.CheckApps["lint"][0] != 15368 {
					t.Fatalf("fixture must have one head and lint alone pinned to Actions: %+v", s)
				}
				if len(e.Admissions) != 1 || e.Admissions[0].Number != 1 {
					t.Fatalf("%s: the window must list #1 among its admissions: %+v", rule.name, e.Admissions)
				}
				got := e.Admissions[0].Readiness
				if rule.check == "" {
					if want := "approved at " + head[:7]; got != want {
						t.Fatalf("%s reads #1 as %q, want %q", rule.name, got, want)
					}
					continue
				}
				if want := "not ready: the required check " + rule.check + " "; !strings.HasPrefix(got, want) {
					t.Fatalf("%s reads #1 as %q, want it to start %q", rule.name, got, want)
				}
			}
		})
	}
}
