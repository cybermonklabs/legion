package delivery

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
)

func TestAWindowSettlementSharesItsTransactionAndRespectsServingMode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event bool
	}{
		{name: "legacy journal failure rolls back the legacy view"},
		{name: "event serving excludes the legacy journal", event: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			head := sha("e")
			window := CIWindow{Repos: []string{repo}}
			seedWindowLanePull(t, ctx, pool, window.Repos, repo, 7, head, "lint")
			listener, records := openJournalCIStore(t, ctx)
			run := contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
				CheckRunID: 700, AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-01-01T00:17:00Z"}
			if err := listener.Record(ctx, run); err != nil {
				t.Fatal(err)
			}
			state, found, err := records.Head(ctx, "acme", "widgets", "7", head)
			if err != nil || !found {
				t.Fatalf("read legacy settlement: found=%t, err=%v", found, err)
			}
			payload := map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": cistore.SummaryOf(state).CheckRuns}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: window.Repos, windowCI: records, heldDurable: heldDurable{tuning: tuningFor(t)}}
			settlement := &contracts.Envelope{SourceEventID: "legacy-check-700", Payload: string(raw)}
			since := journalLastID(t, ctx, pool)
			if row.event {
				cieventstest.ServeForTest(t, pool)
			} else if _, err := pool.Exec(ctx, `alter table merge_window_events add constraint test_no_legacy_check check (kind <> 'check_run')`); err != nil {
				t.Fatal(err)
			}
			_, _ = in.route(ctx, nil, settlement)
			if got := journalRowsSince(t, ctx, pool, since); got != "" {
				t.Fatalf("legacy settlement journalled %q, want no row", got)
			}
			if !row.event {
				var held bool
				if err := pool.QueryRow(ctx, `select exists (select from pull_request_window_checks where repo = $1 and number = 7 and head_sha = $2)`, repo, head).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if held {
					t.Fatal("the legacy view committed despite failure to journal its settlement")
				}
				if _, err := pool.Exec(ctx, `alter table merge_window_events drop constraint test_no_legacy_check`); err != nil {
					t.Fatal(err)
				}
				if _, err := in.route(ctx, nil, settlement); err != nil {
					t.Fatal(err)
				}
				if want := repo + " #7 check_run head=" + head + " github:700 at=2026-01-01T00:17:00Z"; journalRowsSince(t, ctx, pool, since) != want {
					t.Fatalf("retry did not journal the legacy run: want %q", want)
				}
				return
			}
			after := windowLanePosition(t, ctx, pool)
			lane := windowLaneRun{repo: repo, sha: head, name: "lint", id: 701, app: 15368, status: "completed", conclusion: "success"}
			message := windowLaneCompletedAt(t, windowLaneEnvelope(t, lane, "event-check-701"), "2026-01-01T00:18:00Z")
			applyWindowLane(t, ctx, pool, window, repo, head, after, message)
			if want := repo + " #7 check_run head=" + head + " github:701 at=2026-01-01T00:18:00Z"; journalRowsSince(t, ctx, pool, since) != want {
				t.Fatalf("event CI intake did not journal its run: want %q", want)
			}
		})
	}
}
