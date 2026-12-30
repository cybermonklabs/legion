package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func durableAckLines(t *testing.T, lines *eventlinetest.Lines, durable string) []string {
	t.Helper()
	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" && entry["durable"] == durable {
			got = append(got, fmt.Sprintf("%v %v %v %v", entry["stream_seq"], entry["subject_family"], entry["outcome"], entry["delivery_count"]))
		}
	}
	return got
}

func awaitDurableAckLines(t *testing.T, lines *eventlinetest.Lines, durable string, want []string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	var got []string
	waitFor(t, func() bool {
		got = slices.Sorted(slices.Values(durableAckLines(t, lines, durable)))
		return len(got) >= len(want)
	}, func() string {
		return fmt.Sprintf("the lines of %s are %q, want %q", durable, got, want)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("the lines of %s are %q, want %q", durable, got, want)
	}
}

// The delivery intake writes one line for each answer it sends its durable: an acknowledgement, a
// hand-back of an envelope whose head row was not stored, the acknowledgement of a merge's envelope
// that it keeps for reconcile once the head-write cap is spent, an ack line since reconcile's replay
// applies it, and the acknowledgement that gives up one it could not keep, a give_up line and no ack
// line. The cap is shrunk to two deliveries (capHeadWriteDeliveriesAt), and branch_commits is away,
// so a merge's head write fails at every delivery (withoutBranchCommits), as
// TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap drives it; with the table of owed
// envelopes away too, the keep fails until twice the cap's deliveries.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheDeliveryIntakeWritesALineForEachAnswerToItsDurable(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)

	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	kept := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9201, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9201", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "5555555555555555555555555555555555555555",
		"merge_commit_sha": "6666666666666666666666666666666666666666",
	})
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/lint.yml", 9202)
	handled := streamLastSeq(t, natsClient)
	awaitAcknowledged(t, natsClient)

	want := []string{
		fmt.Sprintf("%d github nak 1", kept),
		fmt.Sprintf("%d github ack 2", kept),
		fmt.Sprintf("%d github ack 1", handled),
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)

	if _, err := pool.Exec(ctx, "drop table delivery_owed_envelopes"); err != nil {
		t.Fatalf("drop delivery_owed_envelopes: %v", err)
	}
	lost := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9203, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9203", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	})
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, append(want,
		fmt.Sprintf("%d github nak 1", lost),
		fmt.Sprintf("%d github nak 2", lost),
		fmt.Sprintf("%d github nak 3", lost),
		fmt.Sprintf("%d github give_up 4", lost),
	))
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMergeWhoseWindowRecordAnEarlierDeliveryStoredWritesAnAckLineAtTheCap(t *testing.T) {
	for _, row := range []struct {
		name            string
		refuseFirstSave bool
		want            []string
	}{
		{name: "kept at the cap", want: []string{"github nak 1", "github ack 2"}},
		{name: "kept by a later delivery", refuseFirstSave: true, want: []string{"github nak 1", "github nak 2", "github ack 3"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
			m := newWindowCapMerge(t)
			var owedInserts func() (int, error)
			var later func(handBack int32)
			retentionHandedBack := make(chan struct{})
			if row.refuseFirstSave {
				owedInserts = refuseFirstInsert(t, m.ctx, m.pool, "delivery_owed_envelopes")
				later = func(handBack int32) {
					if handBack != 2 {
						return
					}
					wantNoneSaved(t, m.ctx, m.pool, "before the retention-failure hand-back")
					if inserts, err := owedInserts(); err != nil || inserts != 1 {
						t.Errorf("before the retention-failure hand-back: %d owed writes, %v; want one refused write", inserts, err)
					}
					if err := m.held.Rollback(m.ctx); err != nil {
						t.Errorf("release the merged head's CI write for redelivery: %v", err)
					}
					close(retentionHandedBack)
				}
			}
			m.deliverPastTheLastDeadline(t, later)
			if row.refuseFirstSave {
				select {
				case <-retentionHandedBack:
				default:
					t.Fatal("the refused owed write was acknowledged without a hand-back")
				}
			}
			if saved := owedCount(t, m.ctx, m.pool); saved != 1 {
				t.Fatalf("after the last delivery's deadline: %d saved envelopes, want one", saved)
			}
			if row.refuseFirstSave {
				if inserts, err := owedInserts(); err != nil || inserts != 2 {
					t.Fatalf("after retrying retention: %d owed writes, %v; want one refused and one saved", inserts, err)
				}
			}
			merge := streamLastSeq(t, m.nats)
			want := make([]string, len(row.want))
			for i, answer := range row.want {
				want[i] = fmt.Sprintf("%d %s", merge, answer)
			}
			awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMergeParksItsWindowEventOnlyWithItsLastAnswer(t *testing.T) {
	const malformedBody = `{"action":"closed","number":42,"repository":{"full_name":"acme/widgets"},"pull_request":{"number":42,"state":"closed","merged":true,"labels":"task"}}`
	for _, row := range []struct {
		name               string
		windowRepo         string
		maxDeliveries      uint64
		githubBody         string
		terminalTimeline   bool
		refuseEveryFact    bool
		refuseFirstFact    bool
		refuseEverySave    bool
		refuseFirstSave    bool
		refuseFirstGap     bool
		refuseEveryRepair  bool
		wantSaved          int
		wantRepairs        string
		wantGaps           int
		wantHeads          string
		wantWindowWarnings int
		want               []string
	}{
		{
			name:               "terminal timeline failure with a refused window write below the cap",
			windowRepo:         "acme/widgets",
			maxDeliveries:      2,
			terminalTimeline:   true,
			refuseEveryFact:    true,
			wantRepairs:        "42 not_applied",
			wantWindowWarnings: 1,
			want:               []string{"github nak 1", "github give_up 2"},
		},
		{
			name:             "terminal timeline failure with a refused window write at the cap",
			windowRepo:       "acme/widgets",
			maxDeliveries:    1,
			terminalTimeline: true,
			refuseEveryFact:  true,
			wantRepairs:      "42 not_applied",
			want:             []string{"github give_up 1"},
		},
		{
			name:            "window still fails and envelope saved at once",
			windowRepo:      "acme/widgets",
			maxDeliveries:   1,
			refuseEveryFact: true,
			wantSaved:       1,
			wantRepairs:     "42 not_applied",
			want:            []string{"github give_up 1"},
		},
		{
			name:              "window still fails and so does its park",
			windowRepo:        "acme/widgets",
			maxDeliveries:     1,
			refuseEveryFact:   true,
			refuseEveryRepair: true,
			wantSaved:         1,
			want:              []string{"github give_up 1"},
		},
		{
			name:            "window still fails after a refused save",
			windowRepo:      "acme/widgets",
			maxDeliveries:   1,
			refuseEveryFact: true,
			refuseFirstSave: true,
			wantSaved:       1,
			wantRepairs:     "42 not_applied",
			want:            []string{"github nak 1", "github give_up 2"},
		},
		{
			name:            "window now succeeds after a refused save",
			windowRepo:      "acme/widgets",
			maxDeliveries:   1,
			refuseFirstFact: true,
			refuseFirstSave: true,
			wantSaved:       1,
			wantHeads:       "0000000000000000000000000000000000000042",
			want:            []string{"github nak 1", "github ack 2"},
		},
		{
			name:            "malformed body after a refused save",
			windowRepo:      "acme/widgets",
			maxDeliveries:   1,
			githubBody:      malformedBody,
			refuseFirstSave: true,
			wantSaved:       1,
			wantGaps:        1,
			want:            []string{"github nak 1", "github give_up 2"},
		},
		{
			name:            "malformed body whose park fails after its save is given up",
			windowRepo:      "acme/widgets",
			maxDeliveries:   2,
			githubBody:      malformedBody,
			refuseEverySave: true,
			refuseFirstGap:  true,
			wantSaved:       0,
			wantGaps:        1,
			want:            []string{"github nak 1", "github give_up 2"},
		},
		{
			name:          "malformed body outside the window",
			windowRepo:    "acme/other",
			maxDeliveries: 1,
			githubBody:    malformedBody,
			wantSaved:     1,
			want:          []string{"github ack 1"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			seedWindowRepository(t, ctx, pool)
			if row.refuseEveryFact {
				if _, err := pool.Exec(ctx, `alter table pull_request_window_facts add constraint refuse_every_fact check (false) not valid`); err != nil {
					t.Fatalf("refuse every window fact: %v", err)
				}
			}
			if row.refuseEveryRepair {
				if _, err := pool.Exec(ctx, `alter table merge_window_repairs add constraint refuse_every_repair check (false) not valid`); err != nil {
					t.Fatalf("refuse every window repair: %v", err)
				}
			}
			if row.refuseFirstFact {
				refuseFirstInsert(t, ctx, pool, "pull_request_window_facts")
			}
			if row.refuseEverySave {
				if _, err := pool.Exec(ctx, `alter table delivery_owed_envelopes add constraint refuse_every_save check (false) not valid`); err != nil {
					t.Fatalf("refuse every owed save: %v", err)
				}
			}
			if row.refuseFirstGap {
				refuseFirstInsert(t, ctx, pool, "merge_window_event_gaps")
			}
			var owedInserts func() (int, error)
			if row.refuseFirstSave {
				owedInserts = refuseFirstInsert(t, ctx, pool, "delivery_owed_envelopes")
			}
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			var labeled atomic.Bool
			var reads atomic.Int32
			if row.terminalTimeline {
				fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					mustEncode(t, w, map[string]string{"message": "Not Found"})
				})
			} else {
				answerUnlabeledMergedPull(t, fake, 42, &labeled, &reads)
			}
			natsClient := intakeTestClient(t)
			redeliverHeadWritesSoon(t)
			tuning := tuningFor(t)
			tuning.headWriteMaxDeliveries = row.maxDeliveries
			intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			intake.windowRepos = []string{row.windowRepo}
			startIntake(t, intake)
			awaitBoundDurable(t, natsClient)
			wantNothingParkedAtHandBacks(t, ctx, pool, intake)
			payload, err := json.Marshal(withTestIDs(deployMergePayload(42), "acme/widgets", 42))
			if err != nil {
				t.Fatalf("encode the merge payload: %v", err)
			}
			id := testID(t)
			envelope := contracts.Envelope{
				EventID: id, Source: "github", SourceEventID: id, Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "42"),
				Payload: string(payload), GithubEvent: "pull_request", GithubBody: row.githubBody, TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
			}
			if row.githubBody != "" {
				if _, err := windowSourceOf([]string{"acme/widgets"}, &envelope, nil, nil); !errors.Is(err, errWindowMalformed) {
					t.Fatalf("control: the merge's body in a window of acme/widgets answers %v, want it malformed", err)
				}
			}
			merge, err := natsClient.PublishAckWithin(testwait.Context(t), envelope)
			if err != nil {
				t.Fatalf("publish the merge envelope: %v", err)
			}
			awaitAcknowledged(t, natsClient)
			if saved := owedCount(t, ctx, pool); saved != row.wantSaved {
				t.Fatalf("after the merge's last delivery: %d saved envelopes, want %d", saved, row.wantSaved)
			}
			if row.refuseFirstSave {
				if inserts, err := owedInserts(); err != nil || inserts != 2 {
					t.Fatalf("after the merge's last delivery: %d owed writes, %v; want one refused and one saved", inserts, err)
				}
			}
			var repairs string
			if err := pool.QueryRow(ctx, `select coalesce(string_agg(number || ' ' || reason, ', '), '') from merge_window_repairs`).Scan(&repairs); err != nil || repairs != row.wantRepairs {
				t.Errorf("after the merge's last delivery: the repairs owed are %q, %v; want %q", repairs, err, row.wantRepairs)
			}
			if gaps := windowGapsRecorded(t, ctx, pool); gaps != row.wantGaps {
				t.Errorf("after the merge's last delivery: %d gaps recorded, want %d", gaps, row.wantGaps)
			}
			var heads string
			if err := pool.QueryRow(ctx, `select coalesce(string_agg(head_sha, ', '), '') from pull_request_window_facts`).Scan(&heads); err != nil || heads != row.wantHeads {
				t.Errorf("after the merge's last delivery: the window facts hold the heads %q, %v; want %q", heads, err, row.wantHeads)
			}
			want := make([]string, len(row.want))
			for i, answer := range row.want {
				want[i] = fmt.Sprintf("%d %s", merge.Sequence, answer)
			}
			awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)
			if row.refuseEveryRepair {
				unparked := messagesOf(logs(), "dispatch delivery: a merge window event past its deliveries could not be parked")
				if len(unparked) != 1 || unparked[0]["level"] != "ERROR" || unparked[0]["subject"] != envelope.Topic ||
					!strings.Contains(fmt.Sprint(unparked[0]["error"]), "refuse_every_fact") ||
					!strings.Contains(fmt.Sprint(unparked[0]["error"]), "refuse_every_repair") {
					t.Errorf("the failed park's diagnostic is %v; want one ERROR for %s naming the refused window fact and the refused repair", unparked, envelope.Topic)
				}
			}
			if row.terminalTimeline {
				head := readHead(t, ctx, pool, "acme/widgets", 42)
				if head.State != "merged" || head.HeadSHA != "0000000000000000000000000000000000000042" {
					t.Errorf("after the merge's last delivery: the head is %s at %s, want merged at 0000000000000000000000000000000000000042", head.State, head.HeadSHA)
				}
				if mergeOf42Stored(t, ctx, pool) {
					t.Error("after GitHub answered the timeline pull read with 404, the merge has a timeline row; want none")
				}
				handBacks := messagesOf(logs(), "dispatch delivery: the merge window's write of an event did not commit; handing the envelope back")
				if len(handBacks) != row.wantWindowWarnings {
					t.Errorf("the window write logged %d hand-backs, want %d: %v", len(handBacks), row.wantWindowWarnings, handBacks)
				}
				for _, record := range handBacks {
					cause := fmt.Sprint(record["error"])
					if record["level"] != "WARN" || record["subject"] != envelope.Topic ||
						!strings.Contains(cause, "complete merged PR acme/widgets#42") ||
						!strings.Contains(cause, "pull request not found or gone") || !strings.Contains(cause, "404") ||
						!strings.Contains(cause, "refuse_every_fact") {
						t.Errorf("the window hand-back diagnostic is %v; want a WARN for %s naming both the terminal timeline 404 and refused window fact", record, envelope.Topic)
					}
				}
				processed := messagesOf(logs(), "dispatch delivery: process event")
				if len(processed) != 1 || processed[0]["level"] != "WARN" || processed[0]["subject"] != envelope.Topic ||
					!strings.Contains(fmt.Sprint(processed[0]["error"]), "complete merged PR acme/widgets#42") ||
					!strings.Contains(fmt.Sprint(processed[0]["error"]), "pull request not found or gone") ||
					!strings.Contains(fmt.Sprint(processed[0]["error"]), "404") {
					t.Errorf("the final delivery's process diagnostic is %v; want one WARN for %s naming the terminal timeline 404", processed, envelope.Topic)
				}
				parks := messagesOf(logs(), "dispatch delivery: parked a merge window event; the repair pass reads what it names")
				if len(parks) != 1 || !strings.Contains(fmt.Sprint(parks[0]["error"]), "refuse_every_fact") {
					t.Errorf("the window park diagnostic is %v; want one park naming the refused window fact", parks)
				}
			}
		})
	}
}

func wantNothingParkedAtHandBacks(t *testing.T, ctx context.Context, pool *store.Pool, intake *Intake) {
	t.Helper()
	countHandBacks(t, ctx, pool, intake, func(handBack int32) {
		var claims, repairs, gaps, facts int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from applied_deliveries where effect = $1),
			(select count(*) from merge_window_repairs),
			(select count(*) from merge_window_event_gaps),
			(select count(*) from pull_request_window_facts)`, effectMergeWindow).Scan(&claims, &repairs, &gaps, &facts); err != nil || claims+repairs+gaps+facts != 0 {
			t.Errorf("before hand-back %d: %d merge-window claims, %d repairs, %d gaps and %d window facts, %v; want none", handBack, claims, repairs, gaps, facts, err)
		}
	})
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAPullRequestEventWithAMalformedBodyMovesEventFreshnessOnlyOnceItIsParked(t *testing.T) {
	const (
		number  = 42
		headSHA = "4242424242424242424242424242424242424242"
	)
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 60)
	seedDeliverySettings(t, ctx, pool)
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `update delivery_settings set last_event_at = $1 where singleton`, old); err != nil {
		t.Fatalf("stamp an old last_event_at: %v", err)
	}
	refuseFirstInsert(t, ctx, pool, "merge_window_event_gaps")
	redeliverHeadWritesSoon(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{deliveryRepo}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	handBacks := countHandBacks(t, ctx, pool, intake, func(handBack int32) {
		var heads int
		if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = $1 and number = $2 and head_sha = $3 and state = 'open'`,
			deliveryRepo, number, headSHA).Scan(&heads); err != nil || heads != 1 {
			t.Errorf("before hand-back %d: %d open head rows at %s, %v; want the one the event's own work stored", handBack, heads, headSHA, err)
		}
		settings, err := GetSettings(ctx, pool)
		if err != nil || settings.LastEventAt == nil || !settings.LastEventAt.Equal(old) {
			t.Errorf("before hand-back %d: last_event_at is %v, %v; want it still %v", handBack, settings.LastEventAt, err, old)
		}
	})
	payload, err := json.Marshal(withTestIDs(openedForKey(number, key, headSHA), deliveryRepo, number))
	if err != nil {
		t.Fatalf("encode the opened payload: %v", err)
	}
	id := testID(t)
	opened, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "42"),
		Payload: string(payload), GithubEvent: "pull_request", TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
		GithubBody: `{"action":"opened","number":42,"repository":{"full_name":"acme/widgets"},"pull_request":{"number":42,"state":"open","labels":"task"}}`,
	})
	if err != nil {
		t.Fatalf("publish the opened envelope: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	if got := handBacks.Load(); got != 1 {
		t.Errorf("the event was handed back %d times, want once, for its refused gap", got)
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastEventAt == nil || !settings.LastEventAt.After(old) {
		t.Errorf("after the event was parked: last_event_at is %v, %v; want it past %v", settings.LastEventAt, err, old)
	}
	if gaps := windowGapsRecorded(t, ctx, pool); gaps != 1 {
		t.Errorf("after the event was parked: %d gaps recorded, want one", gaps)
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, []string{
		fmt.Sprintf("%d github nak 1", opened.Sequence),
		fmt.Sprintf("%d github give_up 2", opened.Sequence),
	})
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMalformedWindowEventWritesAGiveUpLine(t *testing.T) {
	for _, input := range []struct {
		name    string
		publish func(*testing.T, *envoybustest.Client)
	}{
		{"body that does not decode", func(t *testing.T, natsClient *envoybustest.Client) {
			t.Helper()
			body := windowReviewBody(7, 701, "alice", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z")
			body["review"].(map[string]any)["id"] = "701"
			publishWindowBody(t, natsClient, "pr.7.review", "pull_request_review", body)
		}},
		{"review with no id", func(t *testing.T, natsClient *envoybustest.Client) {
			t.Helper()
			publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "widgets", "pr.7.review"),
				`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","state":"approved","author":"alice"}`)
		}},
	} {
		for _, row := range []struct {
			name           string
			refuseFirstGap bool
			want           []string
		}{
			{name: "with its gap recorded at once", want: []string{"github give_up 1"}},
			{name: "with its first gap refused", refuseFirstGap: true, want: []string{"github nak 1", "github give_up 2"}},
		} {
			t.Run(input.name+" "+row.name, func(t *testing.T) {
				lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
				pool, ctx := deliveryTestPool(t)
				if row.refuseFirstGap {
					refuseFirstInsert(t, ctx, pool, "merge_window_event_gaps")
				}
				redeliverHeadWritesSoon(t)
				natsClient := intakeTestClient(t)
				intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
					events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
				intake.windowRepos = []string{"acme/widgets"}
				startIntake(t, intake)
				awaitBoundDurable(t, natsClient)
				input.publish(t, natsClient)
				event := streamLastSeq(t, natsClient)
				awaitAcknowledged(t, natsClient)
				if gaps := windowGapsRecorded(t, ctx, pool); gaps != 1 {
					t.Fatalf("%d gaps recorded after the malformed review, want one", gaps)
				}
				want := make([]string, len(row.want))
				for i, answer := range row.want {
					want[i] = fmt.Sprintf("%d %s", event, answer)
				}
				awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)
			})
		}
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMalformedSettlementIsParkedOnlyOnceItsMarkIsStored(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedMarksIssues(t, ctx, pool)
	redeliverHeadWritesSoon(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{marksRepo}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	awaitOpenHeadsMarked(t, logs, deliveryLines, 1)
	storeMarksHead(t, ctx, pool, marksRepo, 70, "1111111111111111111111111111111111111111", "open", marksIssue)
	clearMarks(t, ctx, pool)
	markInserts := refuseFirstInsert(t, ctx, pool, "check_states_owed")
	wantNothingParkedAtHandBacks(t, ctx, pool, intake)
	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "tools", "pr.70.checks"),
		`{"kind":"checks","repo":"acme/tools","number":"70","sha":"1111111111111111111111111111111111111111","check_runs":"acme-unit","generation":2}`)
	settlement := streamLastSeq(t, natsClient)
	awaitAcknowledged(t, natsClient)
	if inserts, err := markInserts(); err != nil || inserts != 2 {
		t.Fatalf("after the settlement's last delivery: %d mark writes, %v; want one refused and one stored", inserts, err)
	}
	if marks := marksByIssue(t, ctx, pool)[marksIssue]; marks != 1 {
		t.Errorf("after the settlement's last delivery: %d marks of %s, want one", marks, marksIssue)
	}
	if gaps := windowGapsRecorded(t, ctx, pool); gaps != 1 {
		t.Errorf("after the settlement's last delivery: %d gaps recorded, want one", gaps)
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, []string{
		fmt.Sprintf("%d github nak 1", settlement),
		fmt.Sprintf("%d github give_up 2", settlement),
	})
}

// The job intake acknowledges each job message as it takes it, and writes that acknowledgement's
// line, naming its own durable. The message's run is of a repository no setting names, so the
// intake reads nothing of it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheJobIntakeWritesALineForEachAcknowledgement(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	jobs := newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), fakeIntakeClock(), loadedSettingsCache(t, ctx, pool))
	jobs.ctx = ctx

	wanted := jobConsumerConfig(tuningFor(t))
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &wanted); err != nil {
		t.Fatalf("create the job durable: %v", err)
	}
	sub, err := jobs.subscribe(wanted.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe to the job durable: %v", err)
	}
	t.Cleanup(func() { _, _ = natsClient.DrainSubscription(sub) })

	payload, err := json.Marshal(map[string]string{"kind": "job", "repo": "acme/elsewhere", "run_id": "700"})
	if err != nil {
		t.Fatalf("encode the job payload: %v", err)
	}
	id := testID(t)
	stored, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: "notifications.github.acme.elsewhere.job.700.completed",
		Payload: string(payload), TraceID: "test-trace", IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the job envelope: %v", err)
	}
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info, err = natsClient.JS().ConsumerInfo(bus.Stream, wanted.Durable)
		return err == nil && info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("the job intake has not acknowledged the job message at %d: %+v, %v", stored.Sequence, info, err)
	})

	awaitDurableAckLines(t, lines, bus.DispatchJobDurable, []string{fmt.Sprintf("%d github ack 1", stored.Sequence)})
	if got := durableAckLines(t, lines, bus.DispatchDeliveryDurable); len(got) != 0 {
		t.Fatalf("the job intake wrote lines naming the delivery durable: %q", got)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnEventThatDoesNotDecodeWritesAGiveUpLine(t *testing.T) {
	topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "7")
	for _, input := range []struct {
		name    string
		publish func(*testing.T, *envoybustest.Client)
	}{
		{"envelope", func(t *testing.T, natsClient *envoybustest.Client) {
			t.Helper()
			if _, err := natsClient.JS().Publish(topic, []byte("not an envelope")); err != nil {
				t.Fatalf("publish an envelope that does not decode: %v", err)
			}
		}},
		{"payload", func(t *testing.T, natsClient *envoybustest.Client) {
			t.Helper()
			publishGitHubEnvelope(t, natsClient, topic, "not a payload")
		}},
	} {
		for _, row := range []struct {
			name           string
			windowRepo     string
			refuseFirstGap bool
			wantGaps       string
			want           []string
		}{
			{name: "in the window", windowRepo: "acme/widgets", wantGaps: "acme/widgets", want: []string{"github give_up 1"}},
			{name: "in the window with its first gap refused", windowRepo: "acme/widgets", refuseFirstGap: true, wantGaps: "acme/widgets", want: []string{"github nak 1", "github give_up 2"}},
			{name: "outside the window", windowRepo: "acme/other", wantGaps: "", want: []string{"github give_up 1"}},
		} {
			t.Run(input.name+" "+row.name, func(t *testing.T) {
				lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
				pool, ctx := deliveryTestPool(t)
				if row.refuseFirstGap {
					refuseFirstInsert(t, ctx, pool, "merge_window_event_gaps")
				}
				redeliverHeadWritesSoon(t)
				natsClient := intakeTestClient(t)
				intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
					events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
				intake.windowRepos = []string{row.windowRepo}
				startIntake(t, intake)
				awaitBoundDurable(t, natsClient)
				input.publish(t, natsClient)
				event := streamLastSeq(t, natsClient)
				awaitAcknowledged(t, natsClient)
				var gaps string
				if err := pool.QueryRow(ctx, `select coalesce(string_agg(coalesce(repo, '(every)'), ','), '') from merge_window_event_gaps`).Scan(&gaps); err != nil || gaps != row.wantGaps {
					t.Fatalf("after the event was acknowledged: the gaps recorded name %q, %v; want %q", gaps, err, row.wantGaps)
				}
				want := make([]string, len(row.want))
				for i, answer := range row.want {
					want[i] = fmt.Sprintf("%d %s", event, answer)
				}
				awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)
			})
		}
	}
}
