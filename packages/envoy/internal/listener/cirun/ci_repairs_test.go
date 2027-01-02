package cirun

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/contractstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	repairHeldCommit   = "c1a5e000000000000000000000000000000000c1"
	repairUnheldCommit = "c1a5e000000000000000000000000000000000c2"
	repairRepo         = "example-org/example-repo"
)

// The listener creates its repairs durable at its start and folds Dispatch's repair answers onto the
// records it holds alone: a suite's answer completes the suite a held record lacked, a listing's
// answer places its run in the attempt it names, a verdict run of another App is kept as a dropped
// run of its suite, and a status context's answer records its terminal status. An answer of a commit
// the store holds no record of makes none, and a replay or an answer with no body is acknowledged
// with nothing written. Every message is acknowledged, so the durable holds none.
func TestARepairAnswerFoldsOnlyOntoHeldRecords(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := parttest.ConnectOwning(t, uri)
	store, err := cistore.Open(testwait.Context(t), client.Conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the CI store's cache: %v", err)
	}
	head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: repairHeldCommit}
	if _, err := store.Record(testwait.Context(t), contracts.CIObservation{
		Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA,
		AppID: contracts.GithubActionsAppID, CheckName: "build", CheckRunID: 11, SuiteID: "900",
		Status: "completed", Conclusion: "success", StartedAt: "2026-12-20T01:00:00Z",
		CompletedAt: "2026-12-20T01:04:00Z", ObservedAt: "2026-12-20T01:04:00Z",
	}); err != nil {
		t.Fatalf("record the held head's run: %v", err)
	}
	logs := &logtest.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := StartRepairs(ctx, client, store, "77", slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the repairs fold to stop", done)
	})
	testwait.Until(t, "the listener to create "+bus.ListenerCIRepairsDurable, func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists && state.Config.FilterSubject == contracts.GithubCIRepairFilter()
	})

	readAt := time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC)
	send := func(reason string, envelope contracts.Envelope) uint64 {
		t.Helper()
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(envelope.Topic, data)
		if err != nil {
			t.Fatalf("publish the %s answer: %v", reason, err)
		}
		return ack.Sequence
	}
	publish := func(in contracts.RepairInput) uint64 {
		t.Helper()
		in.Repo, in.Boundary, in.BoundaryEpoch = repairRepo, 1, 1
		in.ReadAt, readAt = readAt, readAt.Add(time.Second)
		return send(in.Reason, contracts.GithubCIRepairEnvelope(in))
	}
	run := func(id int, name, sha string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"name":%q,"head_sha":%q,"status":"completed","conclusion":"success",`+
			`"started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`, id, name, sha))
	}
	suite := func(id int, sha string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"head_sha":%q,"status":"completed","conclusion":"success",`+
			`"updated_at":"2026-12-20T01:06:00Z","latest_check_runs_count":2,"app":{"id":15368}}`, id, sha))
	}
	listing := contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 11, Attempt: 1, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Status: 200, Phase: contracts.RepairPhaseObject, ListingLast: true, Body: run(11, "build", repairHeldCommit)}
	heldRecord := `"records":1`
	for attempt := 1; !strings.Contains(logs.String(), heldRecord); attempt++ {
		if attempt > 50 {
			t.Fatalf("50 folds of the listing's answer named no held record:\n%s", logs.String())
		}
		folded := strings.Count(logs.String(), "folded an answer")
		publish(listing)
		testwait.Until(t, "the fold of the listing's answer", func() (int, bool) {
			n := strings.Count(logs.String(), "folded an answer")
			return n, n > folded
		})
	}
	send(contracts.RepairReplay, contractstest.Replay{Kind: contracts.GithubCheckRun, Repo: repairRepo, Delivery: "d-replayed",
		Of:   contracts.ReplayOf{PublishedAt: readAt, StreamEpoch: 1, StreamSeq: 1},
		Body: json.RawMessage(fmt.Sprintf(`{"action":"completed","check_run":%s,"repository":{"full_name":%q}}`, run(12, "lint", repairHeldCommit), repairRepo)),
	}.Envelope())
	publish(contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 13, HeadSHA: repairHeldCommit, Reason: contracts.RepairReadFailed,
		Status: 503, Phase: contracts.RepairPhaseObject})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 901, HeadSHA: repairUnheldCommit, Reason: contracts.RepairColdStart,
		Status: 200, Phase: contracts.RepairPhaseObject, BackfillStartedAt: readAt, Body: suite(901, repairUnheldCommit)})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 14, Attempt: 2, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Status: 200, Phase: contracts.RepairPhaseObject, ListingLast: true, Body: run(14, "tester", repairHeldCommit)})
	status := func(id int, context, state, createdAt string) contracts.StatusListEntry {
		return contracts.StatusListEntry{ID: new(int64(id)), Context: &context, State: &state, Description: new(&state),
			TargetURL: new(new("https://example.invalid/" + context)), CreatedAt: &createdAt}
	}
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "deploy", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{
			status(3002, "deploy", "success", "2026-12-20T01:07:00Z"),
			status(3001, "deploy", "failure", "2026-12-20T01:02:00Z"),
		})})
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "preview", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{
			status(3004, "preview", "pending", "2026-12-20T01:08:00Z"),
			status(3003, "preview", "success", "2026-12-20T01:03:00Z"),
		})})
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "deploy", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject})
	publish(contracts.RepairInput{Kind: contracts.GithubWorkflowRun, ObjectID: 777, Attempt: 2, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Need: "10", Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":777,"run_attempt":2,"check_suite_id":900,`+
			`"head_sha":%q,"event":"pull_request","path":".github/workflows/ci.yaml","run_started_at":"2026-12-20T01:20:00Z","status":"in_progress"}`, repairHeldCommit))})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 902, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":902,"head_sha":%q,"status":"in_progress",`+
			`"updated_at":"2026-12-20T01:06:00Z","app":{"id":15368}}`, repairHeldCommit))})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 903, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":903,"head_sha":%q,"status":"completed",`+
			`"conclusion":"success","updated_at":"2026-12-20T01:06:00Z","latest_check_runs_count":5,"app":{"id":57789}}`, repairHeldCommit))})
	last := publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 900, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Need: "2", Status: 200, Phase: contracts.RepairPhaseObject, Body: suite(900, repairHeldCommit)})

	testwait.Until(t, "the durable to have every answer acknowledged", func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.NumPending == 0 && state.NumAckPending == 0 && state.AckFloorStreamSeq >= last
	})
	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	keys, err := kv.Keys()
	if err != nil {
		t.Fatalf("list the CI bucket: %v", err)
	}
	if want := []string{cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)}; !slices.Equal(keys, want) {
		t.Fatalf("the CI bucket holds %q, want only the held head's record %q: an answer of a commit with no record made one", keys, want)
	}
	entry, err := kv.Get(keys[0])
	if err != nil {
		t.Fatalf("read the held record: %v", err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the held record: %v", err)
	}
	if got := st.Suites["900"]; got.Status != "completed" || got.LatestRuns != 2 {
		t.Errorf("the held record's suite 900 = %+v, want it completed with 2 runs counted", got)
	}
	if got := st.Checks["build"]; got.RunAttempt != 1 {
		t.Errorf("the listing's answer left run 11 at attempt %d, want 1", got.RunAttempt)
	}
	if _, recorded := st.Checks["lint"]; recorded {
		t.Errorf("the replay wrote run 12 onto the record: %+v", st.Checks)
	}
	if _, recorded := st.Checks["tester"]; recorded || len(st.DroppedRuns["900"]) != 1 || st.DroppedRuns["900"][0] != 14 || st.JobAttempts[14] != 2 {
		t.Errorf("the tester run of another App: checks %+v, dropped runs %v, job attempts %v; want it unrecorded, dropped on suite 900 and placed in attempt 2",
			st.Checks, st.DroppedRuns, st.JobAttempts)
	}
	if got := st.Statuses["deploy"]; got.State != "success" || got.CreatedAt != "2026-12-20T01:07:00Z" {
		t.Errorf("the status answer recorded %+v, want deploy in success at 01:07, its newest status in a state the record keeps", got)
	}
	if got, recorded := st.Statuses["preview"]; recorded {
		t.Errorf("an answer whose newest status is pending recorded %+v, want nothing: an older status of the list is never folded", got)
	}
	if facts := st.SuiteFacts["900"]; !slices.ContainsFunc(facts.Attempts, func(a cistore.Attempt) bool { return a.Number == 2 }) {
		t.Errorf("the workflow run's answer left suite 900's facts %+v, want attempt 2 among them", facts)
	}
	if _, recorded := st.Suites["902"]; recorded {
		t.Errorf("an in-progress suite's answer was recorded: %+v", st.Suites)
	}
	if _, recorded := st.Suites["903"]; recorded {
		t.Errorf("another App's suite answer was recorded: %+v", st.Suites)
	}
	unread := logs.String()
	for why, times := range map[string]int{"a replay is no read": 1, "the answer carries no body": 2,
		"the answer's newest status is in no state the record keeps": 1, "the record takes no such suite": 2} {
		if got := strings.Count(unread, why); got != times {
			t.Errorf("%d lines acknowledged an answer unread because %q, want %d:\n%s", got, why, times, unread)
		}
	}
}

func linesOf(lines []map[string]any, event string, where map[string]any) []map[string]any {
	var matched []map[string]any
	for _, line := range lines {
		if line["event"] != event {
			continue
		}
		ok := true
		for key, value := range where {
			if line[key] != value {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, line)
		}
	}
	return matched
}

func awaitDurable(t *testing.T, client *bus.Client, consumer, what string, held func(*natsgo.ConsumerInfo) bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return fmt.Sprintf("read the durable %s: %v", consumer, err), false
		}
		return fmt.Sprintf("push-bound %v, %d pending ack, %d pending, ack floor %d", info.PushBound, info.NumAckPending, info.NumPending, info.AckFloor.Stream), held(info)
	})
}
