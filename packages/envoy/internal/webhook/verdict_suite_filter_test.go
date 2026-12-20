package webhook

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"slices"
	"testing"
)

// The listener leaves out of the CI record every check suite whose App cannot hold a head,
// whatever ENVOY_VERDICT_APP_ID holds (contracts.GithubSuiteCanHold): with the setting naming the
// verdict App or unset, only GitHub Actions' suite and the suite naming no App reach the CI
// recorder, and the verdict App's and another App's queued and failed suites do not, while that
// other App's check run still does. ENVOY_VERDICT_APP_ID keeps its own rule beside that one
// (contracts.VerdictAppsOwnSuite): set to Actions' own id, which no deployment does, it leaves out
// Actions' suite too. Whether a queued suite holds its head is the CI store's rule (cistore's
// suiteHolds).
func TestTheVerdictAppSettingKeepsItsRuleBesideTheHoldingSuiteFilter(t *testing.T) {
	suite := func(id int, app, status, conclusion string) []byte {
		field := ""
		if app != "" {
			field = `"app": {"id": ` + app + `}, `
		}
		return fmt.Appendf(nil, `{
			"action": "completed",
			"check_suite": {"id": %d, "status": %q, "conclusion": %q, "updated_at": "2026-11-20T03:00:00Z",
				"head_sha": "abcdef1234567890abcdef1234567890abcdef12", %s"pull_requests": [{"number": 42}]},
			"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
		}`, id, status, conclusion, field)
	}
	run := []byte(`{
		"action": "completed",
		"check_run": {"id": 812, "name": "deploy-preview", "status": "completed", "conclusion": "success", "completed_at": "2026-11-20T03:00:00Z",
			"head_sha": "abcdef1234567890abcdef1234567890abcdef12", "app": {"id": 5341243}, "check_suite": {"id": 811}, "pull_requests": [{"number": 42}]},
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
	}`)
	deliveries := []struct {
		id                      int
		app, status, conclusion string
	}{
		{800, "5341240", "queued", ""},
		{801, "5341240", "completed", "failure"},
		{810, "5341243", "queued", ""},
		{811, "5341243", "completed", "failure"},
		{820, "15368", "completed", "failure"},
		{830, "", "completed", "success"},
	}
	recorded := func(verdictAppID string) (suites, runs []string) {
		t.Helper()
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", verdictAppID, &mockPublisher{}, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		for i, d := range deliveries {
			postDelivery(t, handler, "check_suite", fmt.Sprintf("d-suite-%d", i), suite(d.id, d.app, d.status, d.conclusion), nil)
		}
		postDelivery(t, handler, "check_run", "d-run", run, nil)
		for _, o := range rec.suiteCalls {
			suites = append(suites, fmt.Sprintf("%s app=%s %s/%s", o.SuiteID, o.AppID, o.Status, o.Conclusion))
		}
		for _, o := range rec.calls {
			runs = append(runs, fmt.Sprintf("%s app=%s", o.CheckName, o.AppID))
		}
		return suites, runs
	}
	holding := []string{"820 app=15368 completed/failure", "830 app= completed/success"}
	wantRuns := []string{"deploy-preview app=5341243"}
	for _, setting := range []string{"5341240", ""} {
		if suites, runs := recorded(setting); !slices.Equal(suites, holding) || !slices.Equal(runs, wantRuns) {
			t.Errorf("with ENVOY_VERDICT_APP_ID=%q the CI record took suites %q and runs %q, want suites %q and runs %q: Actions' and the unnamed suite alone, and the other App's run",
				setting, suites, runs, holding, wantRuns)
		}
	}
	if suites, _ := recorded("15368"); !slices.Equal(suites, holding[1:]) {
		t.Errorf("with ENVOY_VERDICT_APP_ID=15368 the CI record took %q, want %q: the setting leaves out its App's suite", suites, holding[1:])
	}
}
