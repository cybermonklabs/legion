package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestAnEventModeWindowSettlementReadsNoLegacyRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		stopsServing bool
	}{
		{name: "event CI serves throughout"},
		{name: "event CI stops serving before the transaction", stopsServing: true},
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
			settlement := &contracts.Envelope{SourceEventID: "legacy-check-700", Payload: string(raw)}
			since := journalLastID(t, ctx, pool)
			cieventstest.ServeForTest(t, pool)
			unread := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: window.Repos, windowCI: unreadCIRecords{t}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if !row.stopsServing {
				if _, err := unread.route(ctx, nil, settlement); err != nil {
					t.Fatalf("an event-mode settlement answered %v, want it handled", err)
				}
				if got := journalRowsSince(t, ctx, pool, since); got != "" {
					t.Fatalf("an event-mode settlement journalled %q, want no row", got)
				}
				return
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			source, err := windowSourceOf(window.Repos, settlement, flatPayload(fields), fields)
			if err != nil {
				t.Fatal(err)
			}
			runs, err := windowLegacyCheckRuns(ctx, pool, unreadCIRecords{t}, unread.windowLog(), source.p)
			if err != nil {
				t.Fatalf("read the legacy runs in event mode: %v", err)
			}
			if _, err := pool.Exec(ctx, `update ci_lane_controls set serving = false`); err != nil {
				t.Fatal(err)
			}
			err = applyWindowSource(withDeliveryID(ctx, settlement.SourceEventID), pool, runs, unread.attributor.approvalCheck, source, nil)
			if !errors.Is(err, errWindowServingMoved) || !errors.Is(err, errWindowNotRecorded) {
				t.Fatalf("the window's write after event CI stopped serving answered %v, want it handed back unrecorded", err)
			}
			if got := journalRowsSince(t, ctx, pool, since); got != "" {
				t.Fatalf("the handed-back settlement journalled %q, want no row", got)
			}
			legacy := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: window.Repos, windowCI: records, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if _, err := legacy.route(ctx, nil, settlement); err != nil {
				t.Fatalf("the settlement's next attempt answered %v", err)
			}
			if want := repo + " #7 check_run head=" + head + " github:700 at=2026-01-01T00:17:00Z"; journalRowsSince(t, ctx, pool, since) != want {
				t.Fatalf("the next attempt journalled %q, want %q", journalRowsSince(t, ctx, pool, since), want)
			}
		})
	}
}

func TestALegacySettlementReadsItsRecordsWithNoTransactionOpen(t *testing.T) {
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
		t.Fatalf("read the settlement's records: found=%t, err=%v", found, err)
	}
	raw, err := json.Marshal(map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": cistore.SummaryOf(state).CheckRuns})
	if err != nil {
		t.Fatal(err)
	}
	since := journalLastID(t, ctx, pool)
	probe := &transactionProbe{t: t, pool: pool, records: records}
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: window.Repos, windowCI: probe, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, &contracts.Envelope{SourceEventID: "legacy-check-700", Payload: string(raw)}); err != nil {
		t.Fatalf("the settlement answered %v", err)
	}
	if probe.asked == 0 {
		t.Fatal("the settlement read no CI records, so this proves nothing")
	}
	if want := repo + " #7 check_run head=" + head + " github:700 at=2026-01-01T00:17:00Z"; journalRowsSince(t, ctx, pool, since) != want {
		t.Fatalf("the settlement journalled %q, want %q", journalRowsSince(t, ctx, pool, since), want)
	}
}

type transactionProbe struct {
	t       *testing.T
	pool    *store.Pool
	records CIRecords
	asked   int
}

func (p *transactionProbe) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	p.asked++
	var open int
	if err := p.pool.QueryRow(ctx, `select count(*) from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend'
			and pid <> pg_backend_pid() and xact_start is not null`).Scan(&open); err != nil {
		p.t.Errorf("look for an open transaction: %v", err)
	}
	if open != 0 {
		p.t.Errorf("open transactions while the CI records are read = %d, want 0", open)
	}
	return p.records.Head(ctx, owner, repo, number, sha)
}

func TestAServingModeMoveIsHandedBackPastItsDeliveries(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	tuning := tuningFor(t)
	in := &Intake{pool: pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuning}}
	msg := &natsgo.Msg{Subject: contracts.GithubTopicPrefix + "acme.widgets.pr.7", Sub: &natsgo.Subscription{},
		Reply: fmt.Sprintf("$JS.ACK.%s.%s.%d.1.1.1767225600000000000.0", bus.Stream, bus.DispatchDeliveryDurable, tuning.headWriteMaxDeliveries)}
	moved := fmt.Errorf("%w: %w", errWindowNotRecorded, errWindowServingMoved)
	if !in.windowNotRecorded(withDeliveryID(ctx, "delivery-moved"), msg, moved) {
		t.Error("a write that event CI's serving mode moved under was not handed back on its last delivery allowed")
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != 0 {
		t.Errorf("repairs owed after the hand-back = %d, want none", owed)
	}
}

type unreadCIRecords struct{ t *testing.T }

func (r unreadCIRecords) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	r.t.Error("the legacy CI records were read while event CI served")
	return cistore.State{}, false, nil
}
