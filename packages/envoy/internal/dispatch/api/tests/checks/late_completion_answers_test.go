//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

type lateAnswers struct {
	Kept, Rerun    string
	Passed, Failed []string
	Settles        bool
}

func TestNoAnswerPassesOnALateCompletion(t *testing.T) {
	t.Parallel()
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{ciLaneFedRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, ciLaneFedRepo)

	var listener *cirecordtest.Store
	var reader *cirecord.Reader
	var settlements *nats.Subscription
	lane := newCILaneFedRigRecording(t, database.Pool, func(publisher *envoybustest.Client) webhooktest.CIRecorder {
		listener = cirecordtest.OpenStore(t, envoybustest.Fixture(publisher.Conn), cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour),
			cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
		if err := listener.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("the listener's CI cache is not ready: %v", err)
		}
		var err error
		if reader, err = cirecord.OpenReader(t.Context(), publisher.Conn, publisher.JS()); err != nil {
			t.Fatalf("open a reader of the listener's record: %v", err)
		}
		if settlements, err = publisher.Conn.SubscribeSync("notifications.github.acme.widgets.pr.*.checks"); err != nil {
			t.Fatalf("subscribe to the settlements: %v", err)
		}
		return listener
	})
	cieventstest.ServeForTest(t, database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	ended := cirecordtest.StartSummaryLoop(ctx, listener, lane.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_legacy_held", "held"), logging.New("listener"))
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the listener's summary loop to stop", ended)
	})

	settled := map[string][]cirecord.Summary{}
	awaitSettlement := func(row cieventstest.LateCompletion) {
		t.Helper()
		for len(settled[row.SHA]) == 0 {
			message, err := settlements.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("wait for the listener to settle %s: %v", row.SHA, err)
			}
			summary := lateSettlement(t, message)
			settled[summary.SHA] = append(settled[summary.SHA], summary)
		}
	}

	rows := cieventstest.LateCompletions(ciLaneFedRepo)
	for index, row := range rows {
		name := row.Name + "/" + string(row.State)
		issue := testserver.IssueInRepository(t, handler, fmt.Sprintf("LATE%c", 'A'+index), ciLaneFedRepo, "A late completion")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			apitest.CiCheckBlock("kept", `negative_control="Break the build." ci_check="`+cieventstest.LateKept[0]+`"`)+
				apitest.CiCheckBlock("rerun", `negative_control="Break the test." ci_check="`+cieventstest.LateRerun+`"`))
		apitest.WriteHead(t, database, ciLaneFedRepo, row.Number, row.SHA, "open", issue.Key)
		deliver := func(what string, deliveries []cieventstest.Delivery) {
			for _, d := range deliveries {
				lane.Deliver(d.Event, d.Body)
			}
			lane.Settle(what)
		}
		read := func() lateAnswers {
			t.Helper()
			answers := lateWindowAnswer(t, database.Pool, row)
			for _, route := range testserver.CiReadsRoutes {
				checks := route.Checks(t, handler, issue.Key)
				if checks["kept"].CI == nil || checks["rerun"].CI == nil {
					t.Fatalf("%s: %s gives a check no ci member: %+v", name, route.Name, checks)
				}
				kept, rerun := checks["kept"].CI.State, checks["rerun"].CI.State
				if answers.Kept != "" && (answers.Kept != kept || answers.Rerun != rerun) {
					t.Errorf("%s: %s says %s and %s, and the other route %s and %s", name, route.Name, kept, rerun, answers.Kept, answers.Rerun)
				}
				answers.Kept, answers.Rerun = kept, rerun
			}
			state, held, err := reader.Head(t.Context(), "acme", "widgets", fmt.Sprint(row.Number), row.SHA)
			if err != nil || !held {
				t.Fatalf("%s: read the listener's record: held %t, %v", name, held, err)
			}
			answers.Settles = cirecordtest.SettlementReady(state)
			return answers
		}

		deliver(name, row.Deliveries)
		if before := read(); !row.Current {
			if before.Kept == model.CIStatePass || len(before.Passed) != 0 || before.Settles {
				t.Errorf("%s: the commit passes before attempt 2's own completion came: %+v", name, before)
			}
		}
		deliver(name+", the rest", row.Finish)
		awaitSettlement(row)
		want := lateAnswers{Kept: model.CIStatePass, Rerun: model.CIStateFail, Passed: cieventstest.LateKept, Failed: []string{cieventstest.LateRerun}, Settles: true}
		if after := read(); fmt.Sprint(after) != fmt.Sprint(want) {
			t.Errorf("%s: with all messages of attempt 2 the answers are %+v, want %+v", name, after, want)
		}
	}

	if err := lane.publisher.Conn.Flush(); err != nil {
		t.Fatal(err)
	}
	for {
		waiting, _, err := settlements.Pending()
		if err != nil {
			t.Fatal(err)
		}
		if waiting == 0 {
			break
		}
		message, err := settlements.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		summary := lateSettlement(t, message)
		settled[summary.SHA] = append(settled[summary.SHA], summary)
	}
	for _, row := range rows {
		got := settled[row.SHA]
		if row.FirstEndsAlone() && len(got) == 2 && got[0].Failed.Count == 0 && got[0].Passed.Count == len(cieventstest.LateKept) {
			got = got[1:]
		}
		if len(got) != 1 || got[0].Failed.Count != 1 || got[0].Passed.Count != len(cieventstest.LateKept) {
			t.Errorf("%s/%s: the listener settled the commit %d times (%+v), want once with 1 failed and %d passed, after at most attempt 1's own result",
				row.Name, row.State, len(got), got, len(cieventstest.LateKept))
		}
	}
}

func lateSettlement(t *testing.T, message *nats.Msg) cirecord.Summary {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatalf("a settlement is no envelope: %v", err)
	}
	var summary cirecord.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		t.Fatalf("a settlement's payload does not decode: %v: %s", err, envelope.Payload)
	}
	return summary
}

func lateWindowAnswer(t *testing.T, pool *store.Pool, row cieventstest.LateCompletion) lateAnswers {
	t.Helper()
	window := delivery.CIWindow{Repos: []string{ciLaneFedRepo}}
	if err := window.RecordHead(t.Context(), pool, cievents.StoreReader{Queryer: pool}, ciLaneFedRepo, row.SHA); err != nil {
		t.Fatalf("record the merge window's view of %s: %v", row.SHA, err)
	}
	var settlement []byte
	if err := pool.QueryRow(t.Context(), `select settlement from pull_request_serving_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		ciLaneFedRepo, row.Number, row.SHA).Scan(&settlement); err != nil {
		t.Fatalf("read the merge window's view of %s: %v", row.SHA, err)
	}
	var view cievents.WindowChecks
	if err := json.Unmarshal(settlement, &view); err != nil {
		t.Fatalf("decode the merge window's view of %s: %v", row.SHA, err)
	}
	return lateAnswers{Passed: slices.Sorted(maps.Keys(view.Passed)), Failed: slices.Sorted(maps.Keys(view.Failed))}
}
