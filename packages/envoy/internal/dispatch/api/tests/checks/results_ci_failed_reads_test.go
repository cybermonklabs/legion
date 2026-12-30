//go:build testhooks

package checks_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type twoFailedReadsCIEvidence struct{}

func (twoFailedReadsCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	run := func(id int64, name string, suite int64) cievidence.CheckRun {
		return cievidence.CheckRun{ID: id, AppID: 15368, AppSlug: "github-actions", Name: name, Status: cievidence.RunCompleted,
			Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: suite}
	}
	return cievents.Head{
		Known: true,
		Runs:  []cievidence.CheckRun{run(411, apitest.CiCheckRun, 41), run(421, "lint", 42)},
		Missing: []cievents.Gap{
			{SuiteID: 41, Name: apitest.CiCheckRun, Reason: cievents.GapGone},
			{SuiteID: 42, Name: "lint", Reason: cievents.GapRepairGaveUp},
		},
	}, nil
}

func TestStoredCIFailuresLeaveDirectAndMappedChecksUnread(t *testing.T) {
	t.Parallel()
	head := apitest.CiRecordSHA(70)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiEvidence = twoFailedReadsCIEvidence{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "RESTF", parityRepo, "Two failed reads at one head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
		apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`)+"\n"+
		apitest.CiCheckBlock("c3", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="build"`))
	apitest.StoreCIChecksMap(t, database, parityRepo, apitest.CiMapCommit, nil, nil, map[string][]string{"build": {apitest.CiCheckRun, "lint"}})
	apitest.WriteHead(t, database, parityRepo, 70, head, "open", issue.Key)
	before := len(github.Requests())
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, issue.Key)
		for id, run := range map[string]string{"c1": apitest.CiCheckRun, "c2": "lint", "c3": "build"} {
			apitest.AssertCI(t, checks[id], run, model.CIStateUnread, core.CiCaseReadFailedForTest,
				apitest.CiUnconcludedLineOf(id, run, core.CiCaseReadFailedForTest))
		}
	}
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Errorf("the two recorded failures sent GitHub requests: %+v", sent)
	}
}

func TestManyUnprovenPullRequestsBoundCIDetailWithoutDroppingCauses(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		logged := &logtest.Buffer{}
		rig := newDiscoveryRigWith(t, appKey, "CIBOUND", func(options *testserver.TestServerOptions) {
			options.App = nil
			options.Logger = slog.New(slog.NewJSONHandler(logged, nil))
		})
		if api.ServerDepsForTest(rig.served).ResultsGitHubForAPI() != nil {
			t.Fatal("the fixture holds a GitHub client, want a store-only read")
		}
		rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		const multibyteRepo = "acme/widgets-部品"
		database := rig.stack.rig.Database
		if _, err := database.Pool.Exec(t.Context(), `update issues set repo = $2 where key = $1`, rig.issue, multibyteRepo); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				title, url, event_at, checked_at, attribution_complete, attribution_rule)
			select $1, number, $2, 'legion/x', 'main', 'open', $3, 'commit_message', 'Tidy the build',
				'https://github.com/' || $1 || '/pull/' || number::text, $4, $4, false, 14
			from generate_series(100, 219) as pulls(number)`, multibyteRepo, unheadedCommit, rig.issue, rig.clock.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		mark, before := logged.Len(), len(rig.stack.counter.Requests())
		read, _ := rig.Read(t, caller, "the CI read of 120 unproven pull requests at one commit")
		lines, id := ciReadLog(t, logged, mark, testserver.CiReadsRoutes[0].Path(rig.issue))
		if sent := rig.stack.counter.Requests()[before:]; len(sent) != 0 {
			t.Errorf("the stored unproven heads sent GitHub requests: %+v", sent)
		}
		ci := apitest.CheckOf(t, read, "c1").CI
		if ci == nil || ci.State != model.CIStateUnread || ci.Case != core.CiCaseReadFailedForTest {
			t.Fatalf("CI is %+v, want unread for read_failed", ci)
		}
		if length := utf8.RuneCountInString(ci.Detail); length > core.CiUnreadDetailRunesForTest || !utf8.ValidString(ci.Detail) {
			t.Errorf("CI detail has %d runes, want at most %d: %q", length, core.CiUnreadDetailRunesForTest, ci.Detail)
		}
		for number := 100; number < 220; number++ {
			requireCICauseOnceFor(t, lines, id, causeWant{ciHistoryDependency,
				map[string]any{"repo": multibyteRepo, "number": float64(number)}, ""}, "c1")
		}
		if causes := causeLines(lines, id, causeWant{ciHistoryDependency, map[string]any{"repo": multibyteRepo}, ""}); len(causes) != 120 {
			t.Errorf("the read wrote %d history causes, want all 120 despite the bounded detail:\n%v", len(causes), causes)
		}
	})
}
