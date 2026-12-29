package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
			if _, err := listener.Record(ctx, run); err != nil {
				t.Fatal(err)
			}
			state, found, err := records.Head(ctx, "acme", "widgets", "7", head)
			if err != nil || !found {
				t.Fatalf("read legacy settlement: found=%t, err=%v", found, err)
			}
			payload := map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": cirecord.SummaryOf(state).CheckRuns}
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
	for _, stopsServing := range []bool{false, true} {
		t.Run(fmt.Sprintf("stops serving before the transaction %t", stopsServing), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			head := sha("e")
			seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "lint")
			fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":700,"conclusion":"failure","app_id":15368}]`)}
			p := map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head}
			cieventstest.ServeForTest(t, pool)
			runs, err := windowLegacyCheckRuns(ctx, pool, repo, unreadCIRecords{t}, slog.Default(), p, fields)
			if err != nil {
				t.Fatal(err)
			}
			if stopsServing {
				if _, err := pool.Exec(ctx, `update ci_lane_controls set serving = false`); err != nil {
					t.Fatal(err)
				}
			}
			source := windowSource{repo: repo, number: 7, p: p, fields: fields}
			since := journalLastID(t, ctx, pool)
			err = applyWindowSourceTx(ctx, pool, runs, mergewindow.ApprovalCheck{}, source, nil)
			if stopsServing {
				if !errors.Is(err, errWindowLegacyUnread) || !errors.Is(err, errWindowNotRecorded) {
					t.Fatalf("the write after event CI stopped serving = %v, want it handed back", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := journalRowsSince(t, ctx, pool, since); got != "" {
				t.Fatalf("the unread settlement journalled %q, want no row", got)
			}
		})
	}
}

func TestAMalformedWindowSettlementReadsNoLegacyRecords(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	head := sha("e")
	seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "lint")
	p := map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head}
	fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`"not a list"`)}
	since := journalLastID(t, ctx, pool)
	err := applyWindowSource(ctx, pool, unreadCIRecords{t}, mergewindow.ApprovalCheck{}, slog.Default(), windowSource{repo: repo, p: p, fields: fields}, nil)
	if !errors.Is(err, errWindowMalformed) {
		t.Fatalf("the malformed settlement answered %v, want malformed without reading legacy CI", err)
	}
	if got := journalRowsSince(t, ctx, pool, since); got != "" {
		t.Fatalf("the malformed settlement journalled %q, want no row", got)
	}
}

type windowPreReadQueries struct {
	store.Queryer
	t       *testing.T
	serving int
}

func (q *windowPreReadQueries) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == "select "+cievents.ServingSelect {
		q.serving++
	} else {
		q.t.Error("the malformed number queried eligibility before it was refused")
	}
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func TestAWindowSettlementRefusesABadNumberBeforeItsEligibilityQuery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	q := &windowPreReadQueries{Queryer: pool, t: t}
	fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`[]`)}
	for _, number := range []string{"", "not-a-number", "0", "-1"} {
		p := map[string]string{"kind": "checks", "repo": "acme/widgets", "number": number, "sha": sha("e")}
		if _, err := windowLegacyCheckRuns(ctx, q, "acme/widgets", unreadCIRecords{t}, slog.Default(), p, fields); !errors.Is(err, errWindowMalformed) {
			t.Errorf("number %q answered %v, want malformed before the eligibility query", number, err)
		}
	}
	if q.serving != 4 {
		t.Errorf("serving-mode reads = %d, want 4 before the number checks", q.serving)
	}
}

func TestAnEventModeWindowJournalIgnoresABadNumber(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	cieventstest.ServeForTest(t, pool)
	p := map[string]string{"kind": "checks", "repo": repo, "number": "0", "sha": sha("e")}
	fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`[]`)}
	since := journalLastID(t, ctx, pool)
	if err := RecordWindowEvents(ctx, pool, nil, []string{repo}, p, fields, "", unreadCIRecords{t}); err != nil {
		t.Fatalf("the event-mode journal answered %v, want the bad number ignored", err)
	}
	if got := journalRowsSince(t, ctx, pool, since); got != "" {
		t.Errorf("the event-mode bad number journalled %q, want none", got)
	}
}

func TestAnIneligibleWindowSettlementReadsNoLegacyRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"a closed pull request", "an old head", "a bad number"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			head := sha("e")
			seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "lint")
			p := map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head}
			switch row {
			case "a closed pull request":
				if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'closed' where repo = $1 and number = 7`, repo); err != nil {
					t.Fatal(err)
				}
			case "an old head":
				p["sha"] = sha("d")
			case "a bad number":
				p["number"] = "0"
			}
			fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":700,"conclusion":"failure","app_id":15368}]`)}
			in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo}, windowCI: unreadCIRecords{t},
				heldDurable: heldDurable{tuning: tuningFor(t)}}
			since := journalLastID(t, ctx, pool)
			payload := map[string]any{"kind": p["kind"], "repo": p["repo"], "number": p["number"], "sha": p["sha"], "check_runs": fields["check_runs"]}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			ctx = withDeliveryID(ctx, "ineligible-settlement")
			if _, err := in.route(ctx, nil, &contracts.Envelope{SourceEventID: "ineligible-settlement", Payload: string(raw)}); err != nil {
				t.Fatalf("the ineligible settlement answered %v, want ordinary completion", err)
			}
			if recorded, err := effectClaimed(ctx, pool, effectMergeWindow); err != nil || !recorded {
				t.Errorf("the ineligible settlement's delivery recorded = %t, error %v, want recorded", recorded, err)
			}
			if got := journalRowsSince(t, ctx, pool, since); got != "" {
				t.Errorf("the ineligible settlement journalled %q, want none", got)
			}
			if row == "a bad number" {
				var reason string
				if err := pool.QueryRow(ctx, `select reason from merge_window_event_gaps where repo = $1`, repo).Scan(&reason); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(reason, errWindowNotRecorded.Error()) {
					t.Errorf("the bad number is parked for %q, want no failed write named", reason)
				}
			}
		})
	}
}

func TestAWindowSettlementThatBecomesEligibleWaitsForItsLegacyRead(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"the pull request reopens", "the head is recorded"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			head := sha("e")
			seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "lint")
			change := `update pull_request_heads set state = $2 where repo = $1 and number = 7`
			before, after := "closed", "open"
			if row == "the head is recorded" {
				change = `update pull_request_window_facts set head_sha = $2 where repo = $1 and number = 7`
				before, after = sha("d"), head
			}
			if _, err := pool.Exec(ctx, change, repo, before); err != nil {
				t.Fatal(err)
			}
			p := map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head}
			fields := map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":700,"conclusion":"failure","app_id":15368}]`)}
			runs, err := windowLegacyCheckRuns(ctx, pool, repo, unreadCIRecords{t}, slog.Default(), p, fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, change, repo, after); err != nil {
				t.Fatal(err)
			}
			ctx = withDeliveryID(ctx, "newly-eligible-settlement")
			source := windowSource{repo: repo, p: p, fields: fields}
			since := journalLastID(t, ctx, pool)
			err = applyWindowSourceTx(ctx, pool, runs, mergewindow.ApprovalCheck{}, source, nil)
			if !errors.Is(err, errWindowLegacyUnread) || !errors.Is(err, errWindowNotRecorded) {
				t.Fatalf("the newly eligible settlement answered %v, want hand-back for unread CI", err)
			}
			in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo},
				heldDurable: heldDurable{tuning: tuningFor(t)}}
			msg := &natsgo.Msg{Subject: contracts.GithubTopicPrefix + "acme.widgets.pr.7", Sub: &natsgo.Subscription{},
				Reply: fmt.Sprintf("$JS.ACK.%s.%s.%d.1.1.1767225600000000000.0", bus.Stream, bus.DispatchDeliveryDurable, in.tuning.headWriteMaxDeliveries)}
			if end := in.windowNotRecorded(ctx, msg, err); end != deliverHandBack {
				t.Fatalf("the newly eligible settlement ended with %v, want hand-back", end)
			}
			if recorded, err := effectClaimed(ctx, pool, effectMergeWindow); err != nil || recorded {
				t.Errorf("the handed-back delivery recorded = %t, error %v, want unrecorded", recorded, err)
			}
			if got := journalRowsSince(t, ctx, pool, since); got != "" {
				t.Fatalf("the unread settlement journalled %q, want none", got)
			}
			var checks int
			if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_checks where repo = $1 and number = 7 and head_sha = $2`, repo, head).Scan(&checks); err != nil {
				t.Fatal(err)
			}
			if checks != 0 {
				t.Fatalf("the handed-back settlement stored %d check rows, want none", checks)
			}
			listener, records := openJournalCIStore(t, ctx)
			if _, err := listener.Record(ctx, contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
				CheckRunID: 700, AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-01-01T00:17:00Z"}); err != nil {
				t.Fatal(err)
			}
			probe := &transactionProbe{t: t, pool: pool, records: records}
			in.windowCI = probe
			if err := in.applyWindow(ctx, &contracts.Envelope{}, p, fields); err != nil {
				t.Fatalf("the repeated settlement answered %v", err)
			}
			if probe.asked != 1 {
				t.Errorf("the repeated settlement read CI records %d times, want once", probe.asked)
			}
			want := repo + " #7 check_run head=" + head + " github:700 at=2026-01-01T00:17:00Z"
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Errorf("the repeated settlement journalled %q, want %q", got, want)
			}
		})
	}
}

func TestALegacySettlementReadsItsRecordsWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	head := sha("e")
	seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "lint")
	listener, records := openJournalCIStore(t, ctx)
	run := contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
		CheckRunID: 700, AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-01-01T00:17:00Z"}
	if _, err := listener.Record(ctx, run); err != nil {
		t.Fatal(err)
	}
	state, found, err := records.Head(ctx, "acme", "widgets", "7", head)
	if err != nil || !found {
		t.Fatalf("read the settlement's records: found=%t, err=%v", found, err)
	}
	raw, err := json.Marshal(map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": cirecord.SummaryOf(state).CheckRuns})
	if err != nil {
		t.Fatal(err)
	}
	since := journalLastID(t, ctx, pool)
	probe := &transactionProbe{t: t, pool: pool, records: records}
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo}, windowCI: probe, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, &contracts.Envelope{SourceEventID: "legacy-check-700", Payload: string(raw)}); err != nil {
		t.Fatalf("the settlement answered %v", err)
	}
	if probe.asked != 1 {
		t.Fatalf("the settlement read CI records %d times, want once", probe.asked)
	}
	want := repo + " #7 check_run head=" + head + " github:700 at=2026-01-01T00:17:00Z"
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("the settlement journalled %q, want %q", got, want)
	}
}

type transactionProbe struct {
	t       *testing.T
	pool    *store.Pool
	records CIRecords
	asked   int
}

func (p *transactionProbe) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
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
	moved := fmt.Errorf("%w: %w", errWindowNotRecorded, errWindowLegacyUnread)
	if end := in.windowNotRecorded(withDeliveryID(ctx, "delivery-moved"), msg, moved); end != deliverHandBack {
		t.Errorf("the serving-mode move ended its last delivery with %v, want it handed back (%v)", end, deliverHandBack)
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

func (r unreadCIRecords) Head(context.Context, string, string, string, string) (cirecord.State, bool, error) {
	r.t.Error("the legacy CI records were read despite an excluded or malformed settlement")
	return cirecord.State{}, false, nil
}
