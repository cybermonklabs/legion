package delivery

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAcceptRMEqualTimeReplayOnTheOtherSpelling(t *testing.T) {
	const name, app, head = "Dispatch verification", "5341305", "h1"
	for _, order := range []struct {
		name  string
		repos [2]string
	}{
		{"replay delivered last", [2]string{"widgets", "Widgets"}},
		{"replay delivered first", [2]string{"Widgets", "widgets"}},
	} {
		t.Run(order.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, head)
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			apps := []string{app, "5341240"}
			writer, err := cistore.Open(ctx, bustest.Fixture(conn), logging.New("listener"),
				cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithVerificationApps(apps))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(writer.StopWatch)
			if err := writer.WaitForCacheReady(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			js, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			reader, err := cistore.OpenReader(conn, js)
			if err != nil {
				t.Fatal(err)
			}

			record := func(repo, check, app, word, at string, id uint64) {
				t.Helper()
				if err := writer.Record(ctx, contracts.CIObservation{Owner: "acme", Repo: repo, Number: "7", SHA: head,
					CheckName: check, CheckRunID: id, AppID: app, Status: "completed", Conclusion: word, ObservedAt: at}); err != nil {
					t.Fatal(err)
				}
			}
			state := func(repo string) cistore.State {
				t.Helper()
				s, ok, err := reader.Head(ctx, "acme", repo, "7", head)
				if err != nil || !ok {
					t.Fatalf("read %s: found=%v err=%v", repo, ok, err)
				}
				return s
			}
			deliver := func(repo string, s cistore.State) {
				t.Helper()
				summary := cistore.SummaryOf(s, true)
				summary.Kind, summary.Repo, summary.Number = "checks", "acme/"+repo, "7"
				raw, err := json.Marshal(summary)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(raw)); err != nil {
					t.Fatal(err)
				}
			}
			assertRead := func(want string) {
				t.Helper()
				merged := cistore.MergeStates(state(order.repos[0]), state(order.repos[1]))
				if got := merged.Checks[name].Conclusion; got != want {
					t.Errorf("merged records read %q, want %q", got, want)
				}
				runs := windowAppsCheckRuns(t, ctx, pool, head)
				got := ""
				for _, run := range runs {
					if run.Name == name && run.App == 5341305 {
						got = run.Conclusion
					}
				}
				_, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{name}, map[string][]int64{name: {5341305}})
				if got != want || failed != (want != "success") {
					t.Errorf("window read %q, pinned check unsuccessful=%v, want %q", got, failed, want)
				}
			}

			for _, repo := range order.repos {
				record(repo, "ci-ok", "15368", "success", "2026-11-22T00:00:00Z", 1)
			}
			const at = "2026-11-22T00:20:00Z"
			record("widgets", name, app, "success", at, 200)
			record("widgets", name, app, "failure", at, 200)
			record("Widgets", name, app, "success", at, 200)
			for _, repo := range order.repos {
				deliver(repo, state(repo))
			}
			assertRead("failure")

			record("Widgets", name, app, "success", "2026-11-22T00:21:00Z", 200)
			deliver("Widgets", state("Widgets"))
			assertRead("success")
		})
	}
}
