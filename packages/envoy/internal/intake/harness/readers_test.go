//go:build intake_harness && unix

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readersLedgerEntry struct {
	Step        string         `json:"step"`
	Kind        string         `json:"kind"`
	DeliveryID  string         `json:"delivery_id,omitempty"`
	Event       string         `json:"event,omitempty"`
	HTTPStatus  int            `json:"http_status,omitempty"`
	Template    string         `json:"template,omitempty"`
	TemplateSHA string         `json:"template_sha256,omitempty"`
	Derived     map[string]any `json:"derived,omitempty"`
	Settlement  map[string]any `json:"settlement,omitempty"`
	Observation any            `json:"observation,omitempty"`
}

// TestIntakeReadersNative implements Verification v96 ip-v-readers against the
// same-head receiver, processor, Dispatch (merge window enabled) and full
// production daemon startup/intake consumer with no webhook-taking session
// listener.
func TestIntakeReadersNative(t *testing.T) {
	// Not parallel: starts a full multi-process NATS, broker, intake, Dispatch
	// and daemon stack under RUN.
	verdict := NewVerdict("ip-v-readers")
	runDir := os.Getenv("RUN")
	if runDir == "" {
		runDir = t.TempDir()
	}
	stackDir := filepath.Join(runDir, "readers-stack")
	artifactsDir := filepath.Join(runDir, "readers-artifacts")
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Register verdict write before Start so prerequisite or cleanup failures
	// still write a failing verdict and never produce a passing artifact.
	t.Cleanup(func() {
		verdict.Write(t, filepath.Join(runDir, "verdict-readers.json"))
	})

	const (
		prA = 101
		prB = 102
	)
	repo := "readers-owner/readers-" + randomHex(t, 4)
	owner, name := readersSplitRepo(t, repo)
	sharedSHA := randomHex(t, 20)
	heads := []ReadersHead{
		{Number: prA, SHA: sharedSHA},
		{Number: prB, SHA: sharedSHA},
	}

	var ledger []readersLedgerEntry
	repoRoot := readersRepoRoot(t)
	envoyDir := filepath.Join(repoRoot, "packages", "envoy")
	recordedDigests := readersCommittedDigests(t, filepath.Join(envoyDir, "scripts/fixtures/github/recorded"))
	completedTpl, completedRel, completedSHA := readersLoadVerifiedFixture(t, envoyDir, "scripts/fixtures/github/recorded/check_run-completed.json", recordedDigests)
	createdTpl, createdRel, createdSHA := readersLoadVerifiedFixture(t, envoyDir, "scripts/fixtures/github/recorded/check_run-created.json", recordedDigests)
	reviewTpl, reviewRel, reviewSHA := readersLoadVerifiedFixture(t, envoyDir, "scripts/fixtures/github/recorded/pull_request_review-submitted.json", recordedDigests)
	opts := ReadersOptions(t, repo, heads)
	opts.Dir = stackDir
	stack := Start(t, opts)
	stack.RecordBinaries(t, verdict)

	readers := StartReaders(t, stack, repo, heads)
	readers.RecordBinaries(t, verdict)

	// Export only an explicit allowlist of sanitized artifacts; never archive
	// Stack.Dir, seed files, token files or broker private state.
	t.Cleanup(func() {
		readers.Export(t)
		readersExportStackArtifacts(t, stack, readers, artifactsDir, map[string]any{
			"check_run_completed_fixture": map[string]string{"path": completedRel, "sha256": completedSHA},
			"check_run_created_fixture":   map[string]string{"path": createdRel, "sha256": createdSHA},
			"review_submitted_fixture":    map[string]string{"path": reviewRel, "sha256": reviewSHA},
		}, ledger)
	})

	// Step 0: Handover and reader readiness prerequisites.
	stopped := stack.AwaitKey(t, bus.WebhookRedeliveryBucket, "stopped")
	taken := stack.AwaitKey(t, bus.IntakeStateBucket, "handover.taken")
	verdict.Assert(t, "prerequisites-handover", stopped.Revision() > 0 && taken.Revision() > 0, map[string]any{
		"stopped_revision":        stopped.Revision(),
		"handover_taken_revision": taken.Revision(),
	})

	initDaemonA, err := readers.ReadDaemon(repo, prA, "", sharedSHA, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	initDaemonB, err := readers.ReadDaemon(repo, prB, "", sharedSHA, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	initWindowA, err := readers.ReadWindow(repo, prA, sharedSHA)
	if err != nil {
		t.Fatal(err)
	}
	initWindowB, err := readers.ReadWindow(repo, prB, sharedSHA)
	if err != nil {
		t.Fatal(err)
	}
	verdict.Assert(t, "prerequisites-readers-ready",
		initDaemonA.HeadSHA == sharedSHA && initDaemonA.CheckedHead == "" && strings.EqualFold(initDaemonA.IssueGitHubRepo, repo) &&
			initDaemonB.HeadSHA == sharedSHA && initDaemonB.CheckedHead == "" && strings.EqualFold(initDaemonB.IssueGitHubRepo, repo) &&
			!initWindowA.Present && !initWindowB.Present,
		map[string]any{
			"readiness":   readers.readiness,
			"daemon_pr_a": initDaemonA,
			"daemon_pr_b": initDaemonB,
			"window_pr_a": initWindowA,
			"window_pr_b": initWindowB,
		},
	)

	nc, js := stack.Provisioning(t)
	ciReader, err := cistore.OpenReader(nc, js)
	if err != nil {
		t.Fatalf("open cistore reader: %v", err)
	}
	streamInfo, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s stream info: %v", bus.Stream, err)
	}
	cursor := streamInfo.State.LastSeq

	// Step 1: Deliver initial check runs for PR A on sharedSHA (unit-test queued
	// first so build folds into the exact same generation-1 record before unit-test
	// completes and releases the head to settle).
	t0 := time.Now().UTC().Truncate(time.Second)
	for _, spec := range []struct {
		tpl        []byte
		rel        string
		sha        string
		id         int64
		name       string
		status     string
		conclusion string
		at         time.Time
	}{
		{createdTpl, createdRel, createdSHA, 910001, "unit-test", "queued", "", t0},
		{completedTpl, completedRel, completedSHA, 910002, "build", "completed", "failure", t0},
	} {
		body, derived := readersDeriveCheckRun(t, spec.tpl, repo, owner, name, prA, sharedSHA, spec.id, spec.name, spec.status, spec.conclusion, spec.at)
		deliveryID := fmt.Sprintf("readers-s1-%d-%s-%s", spec.id, spec.status, randomHex(t, 6))
		status := stack.SendGitHub(t, deliveryID, "check_run", body)
		ledger = append(ledger, readersLedgerEntry{
			Step: "step-1-initial-checks", Kind: "webhook_send", DeliveryID: deliveryID,
			Event: "check_run", HTTPStatus: status, Template: spec.rel,
			TemplateSHA: spec.sha, Derived: derived,
		})
		if status != 200 {
			t.Fatalf("step 1 check_run %s (%s) answered HTTP %d", spec.name, spec.status, status)
		}
	}
	if !testwait.Holds(waitBound(t, 30*time.Second), 100*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		st, present, err := ciReader.Head(ctx, owner, name, strconv.Itoa(prA), sharedSHA)
		if err != nil || !present {
			return false
		}
		u, uOK := st.Checks["unit-test"]
		b, bOK := st.Checks["build"]
		return uOK && u.CheckRunID == 910001 && bOK && b.CheckRunID == 910002 && b.Status == "completed"
	}) {
		t.Fatalf("processor did not fold initial unit-test+build observations into envoy_ci_state\nprocessor:\n%s", stack.Processor().LogTail(80))
	}
	unitDoneBody, unitDoneDerived := readersDeriveCheckRun(t, completedTpl, repo, owner, name, prA, sharedSHA, 910001, "unit-test", "completed", "success", t0.Add(time.Second))
	unitDoneDelivery := "readers-s1-910001-completed-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, unitDoneDelivery, "check_run", unitDoneBody); status != 200 {
		t.Fatalf("step 1 unit-test completion answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-1-initial-checks", Kind: "webhook_send", DeliveryID: unitDoneDelivery,
		Event: "check_run", HTTPStatus: 200, Template: completedRel,
		TemplateSHA: completedSHA, Derived: unitDoneDerived,
	})
	s1Msg, s1Env, s1Raw, s1Sum := readersAwaitSettlement(t, stack, cursor, repo, prA, sharedSHA, 910002)
	cursor = s1Msg.Sequence
	wantTopicA := contracts.GithubSubject(owner, name, fmt.Sprintf("pr.%d.checks", prA))
	_, s1HasGen := s1Raw["generation"]
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-1-initial-checks", Kind: "settlement_published",
		Settlement: map[string]any{
			"sequence": s1Msg.Sequence, "subject": s1Msg.Subject, "topic": s1Env.Topic,
			"event_id": s1Env.EventID, "source_event_id": s1Env.SourceEventID,
			"dedupe_key": s1Env.DedupeKey, "has_generation": s1HasGen,
			"generation": s1Sum.Generation, "snapshot": s1Sum.Snapshot,
			"check_runs": s1Sum.CheckRuns, "failed": s1Sum.Failed.Checks, "passed": s1Sum.Passed.Checks,
		},
	})

	s1TopicOK := s1Msg.Subject == wantTopicA && s1Env.Topic == wantTopicA
	verdict.Assert(t, "settlement-1-topic", s1TopicOK, map[string]any{
		"sequence": s1Msg.Sequence, "subject": s1Msg.Subject, "topic": s1Env.Topic, "want_topic": wantTopicA,
	})
	// A head's generation is the count of its record's earlier snapshot changes (cistore's
	// sealRecord), 0 for a head whose first write settled it, so the check asks that the field be
	// present, which the missing-generation control removes.
	s1GenOK := s1HasGen
	verdict.Assert(t, "settlement-1-generation-present", s1GenOK, map[string]any{
		"sequence": s1Msg.Sequence, "has_generation": s1HasGen, "generation": s1Sum.Generation, "snapshot": s1Sum.Snapshot,
	})
	verdict.Assert(t, "settlement-1-published",
		s1Sum.Repo == repo && s1Sum.Number == strconv.Itoa(prA) && s1Sum.SHA == sharedSHA &&
			slices.Equal(s1Sum.Failed.Checks, []string{"build"}) && slices.Equal(s1Sum.Passed.Checks, []string{"unit-test"}) &&
			readersHasCheckRun(s1Sum.CheckRuns, "unit-test", 910001, "success") &&
			readersHasCheckRun(s1Sum.CheckRuns, "build", 910002, "failure"),
		map[string]any{
			"sequence": s1Msg.Sequence, "event_id": s1Env.EventID, "dedupe_key": s1Env.DedupeKey,
			"summary": s1Sum,
		},
	)

	// Wait for readers. If a control broke topic or generation, wait until both
	// durable consumers have acknowledged s1Msg.Sequence so the refusal/drop is
	// proven deterministically rather than by an arbitrary timeout alone. Each
	// consumer's outcome is recorded: one short of that sequence, or one whose
	// state could not be read, proves no drop.
	var obs1 ReadersObservation
	ackFloors := map[string]string{}
	if s1TopicOK && s1GenOK {
		obs1, err = readers.AwaitBounded(t, s1Env, s1Msg.Sequence, 45*time.Second)
	} else {
		for _, durable := range []string{readers.Consumer, bus.DispatchDeliveryDurable} {
			ackFloors[durable] = "reached"
			if ackErr := readersAwaitConsumerAckFloor(t, stack, durable, s1Msg.Sequence, 25*time.Second); ackErr != nil {
				ackFloors[durable] = ackErr.Error()
			}
		}
		obs1, err = readers.AwaitBounded(t, s1Env, s1Msg.Sequence, 2*time.Second)
	}
	// PR B's daemon row was seeded and read at readiness, and ReadWindow answers
	// a missing window row with Present false and no error: an error from either
	// read is a failed read, never PR B's absence.
	step1DaemonB, step1DaemonBErr := readers.ReadDaemon(repo, prB, "", sharedSHA, 0, "")
	step1WindowB, step1WindowBErr := readers.ReadWindow(repo, prB, sharedSHA)
	step1DaemonBUnchecked := step1DaemonBErr == nil && step1DaemonB.CheckedHead == ""
	step1WindowBAbsent := step1WindowBErr == nil && !step1WindowB.Present
	daemonRefusedMissingGen := strings.Contains(readers.FullLog(), "generation is absent or not a whole number")
	s1DaemonOK := err == nil &&
		obs1.Daemon.ProcessedEventCount == 1 &&
		obs1.Daemon.CheckedHead == sharedSHA &&
		obs1.Daemon.Generation == int64(s1Sum.Generation) &&
		obs1.Daemon.Snapshot == s1Sum.Snapshot &&
		slices.Equal(obs1.Daemon.Failing, []string{"build"}) &&
		obs1.Daemon.HeadRunSettlementMatches == 1 &&
		len(obs1.Daemon.HeadRunSteps) == 1 &&
		step1DaemonBUnchecked
	verdict.Assert(t, "settlement-1-daemon-recorded", s1DaemonOK, map[string]any{
		"await_error":                 readersErrString(err),
		"daemon_refused_missing_gen":  daemonRefusedMissingGen,
		"consumer_ack_floors":         ackFloors,
		"daemon_pr_a":                 obs1.Daemon,
		"daemon_pr_b_still_unchecked": step1DaemonBUnchecked,
		"daemon_pr_b_read_error":      readersErrString(step1DaemonBErr),
	})
	s1WindowOK := obs1.Window.Present &&
		!obs1.Window.Unread &&
		obs1.Window.Generation == s1Sum.Generation &&
		obs1.Window.Snapshot == s1Sum.Snapshot &&
		slices.Equal(obs1.Window.FailedChecks, []string{"build"}) &&
		step1WindowBAbsent
	verdict.Assert(t, "settlement-1-window-recorded", s1WindowOK, map[string]any{
		"consumer_ack_floors":      ackFloors,
		"window_pr_a":              obs1.Window,
		"window_pr_b_still_absent": step1WindowBAbsent,
		"window_pr_b_read_error":   readersErrString(step1WindowBErr),
	})
	ledger = append(ledger, readersLedgerEntry{Step: "step-1-initial-checks", Kind: "intermediate_observation", Observation: obs1})
	if !s1TopicOK || !s1GenOK || !s1DaemonOK || !s1WindowOK {
		// Control or real failure already recorded with concrete runtime evidence.
		t.FailNow()
	}

	// Step 2: Rerun on PR A, same sharedSHA (build rerun id 910003 succeeds).
	t1 := t0.Add(2 * time.Second)
	rerunBody, rerunDerived := readersDeriveCheckRun(t, completedTpl, repo, owner, name, prA, sharedSHA, 910003, "build", "completed", "success", t1)
	rerunDelivery := "readers-s2-rerun-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, rerunDelivery, "check_run", rerunBody); status != 200 {
		t.Fatalf("step 2 rerun check_run answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-2-rerun-same-sha", Kind: "webhook_send", DeliveryID: rerunDelivery,
		Event: "check_run", HTTPStatus: 200, Template: completedRel,
		TemplateSHA: completedSHA, Derived: rerunDerived,
	})

	s2Msg, s2Env, s2Raw, s2Sum := readersAwaitSettlement(t, stack, cursor, repo, prA, sharedSHA, 910003)
	cursor = s2Msg.Sequence
	_, s2HasGen := s2Raw["generation"]
	verdict.Assert(t, "settlement-2-rerun-published",
		s2Msg.Sequence > s1Msg.Sequence &&
			s2Msg.Subject == wantTopicA &&
			s2Env.EventID != s1Env.EventID &&
			s2HasGen && s2Sum.Generation > s1Sum.Generation &&
			s2Sum.Snapshot != s1Sum.Snapshot &&
			s2Sum.SupersededSettlement == "true" &&
			len(s2Sum.Failed.Checks) == 0 &&
			readersHasCheckRun(s2Sum.CheckRuns, "build", 910003, "success") &&
			readersHasCheckRun(s2Sum.CheckRuns, "unit-test", 910001, "success"),
		map[string]any{
			"sequence": s2Msg.Sequence, "prev_sequence": s1Msg.Sequence,
			"subject": s2Msg.Subject, "event_id": s2Env.EventID, "dedupe_key": s2Env.DedupeKey,
			"summary": s2Sum,
		},
	)

	obs2 := readers.Await(t, s2Env, s2Msg.Sequence)
	// As at step 1, a failed read of PR B's window row is no proof it is absent.
	step2WindowB, step2WindowBErr := readers.ReadWindow(repo, prB, sharedSHA)
	step2WindowBAbsent := step2WindowBErr == nil && !step2WindowB.Present
	s2StepsInOrder := len(obs2.Daemon.HeadRunSteps) == 2 &&
		obs2.Daemon.HeadRunSteps[0].Generation == int64(s1Sum.Generation) &&
		obs2.Daemon.HeadRunSteps[0].Snapshot == s1Sum.Snapshot &&
		obs2.Daemon.HeadRunSteps[1].Generation == int64(s2Sum.Generation) &&
		obs2.Daemon.HeadRunSteps[1].Snapshot == s2Sum.Snapshot
	s2ProcessedOrdered := obs1.Daemon.ProcessedAt != nil && obs2.Daemon.ProcessedAt != nil &&
		!obs2.Daemon.ProcessedAt.Before(*obs1.Daemon.ProcessedAt)
	verdict.Assert(t, "settlement-2-daemon-order",
		obs2.Daemon.ProcessedEventCount == 1 &&
			s2ProcessedOrdered &&
			obs2.Daemon.Generation == int64(s2Sum.Generation) &&
			obs2.Daemon.Snapshot == s2Sum.Snapshot &&
			len(obs2.Daemon.Failing) == 0 &&
			obs2.Daemon.HeadRunSettlementMatches == 1 &&
			s2StepsInOrder &&
			obs2.Daemon.ConsumerPositionSeq >= s2Msg.Sequence,
		map[string]any{
			"s1_processed_at": obs1.Daemon.ProcessedAt,
			"s2_processed_at": obs2.Daemon.ProcessedAt,
			"daemon_pr_a":     obs2.Daemon,
		},
	)
	s2WindowOrdered := obs1.Window.UpdatedAt != nil && obs2.Window.UpdatedAt != nil &&
		!obs2.Window.UpdatedAt.Before(*obs1.Window.UpdatedAt)
	verdict.Assert(t, "settlement-2-window-order",
		obs2.Window.Present && !obs2.Window.Unread &&
			s2WindowOrdered &&
			obs2.Window.Generation == s2Sum.Generation &&
			obs2.Window.Snapshot == s2Sum.Snapshot &&
			len(obs2.Window.FailedChecks) == 0 &&
			readersHasCheckRun(obs2.Window.CheckRuns, "build", 910003, "success") &&
			step2WindowBAbsent,
		map[string]any{
			"s1_updated_at":            obs1.Window.UpdatedAt,
			"s2_updated_at":            obs2.Window.UpdatedAt,
			"window_pr_a":              obs2.Window,
			"window_pr_b_still_absent": step2WindowBAbsent,
			"window_pr_b_read_error":   readersErrString(step2WindowBErr),
		},
	)
	ledger = append(ledger, readersLedgerEntry{Step: "step-2-rerun-same-sha", Kind: "intermediate_observation", Observation: obs2})

	// Step 3: Same sharedSHA on second PR (prB).
	t2 := t1.Add(2 * time.Second)
	prBBody, prBDerived := readersDeriveCheckRun(t, completedTpl, repo, owner, name, prB, sharedSHA, 910004, "build", "completed", "failure", t2)
	prBDelivery := "readers-s3-prb-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, prBDelivery, "check_run", prBBody); status != 200 {
		t.Fatalf("step 3 PR B check_run answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-3-second-pr-same-sha", Kind: "webhook_send", DeliveryID: prBDelivery,
		Event: "check_run", HTTPStatus: 200, Template: completedRel,
		TemplateSHA: completedSHA, Derived: prBDerived,
	})

	s3Msg, s3Env, s3Raw, s3Sum := readersAwaitSettlement(t, stack, cursor, repo, prB, sharedSHA, 910004)
	cursor = s3Msg.Sequence
	wantTopicB := contracts.GithubSubject(owner, name, fmt.Sprintf("pr.%d.checks", prB))
	_, s3HasGen := s3Raw["generation"]
	verdict.Assert(t, "settlement-3-second-pr-published",
		s3Msg.Sequence > s2Msg.Sequence &&
			s3Msg.Subject == wantTopicB && s3Env.Topic == wantTopicB &&
			s3HasGen &&
			s3Sum.Repo == repo && s3Sum.Number == strconv.Itoa(prB) && s3Sum.SHA == sharedSHA &&
			slices.Equal(s3Sum.Failed.Checks, []string{"build"}),
		map[string]any{
			"sequence": s3Msg.Sequence, "subject": s3Msg.Subject,
			"event_id": s3Env.EventID, "dedupe_key": s3Env.DedupeKey, "summary": s3Sum,
		},
	)

	obs3 := readers.Await(t, s3Env, s3Msg.Sequence)
	step3DaemonA, err := readers.ReadDaemon(repo, prA, s2Env.EventID, sharedSHA, int64(s2Sum.Generation), s2Sum.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	step3WindowA, err := readers.ReadWindow(repo, prA, sharedSHA)
	if err != nil {
		t.Fatal(err)
	}
	verdict.Assert(t, "settlement-3-daemon-second-pr",
		obs3.Daemon.ProcessedEventCount == 1 &&
			obs3.Daemon.CheckedHead == sharedSHA &&
			obs3.Daemon.Generation == int64(s3Sum.Generation) &&
			obs3.Daemon.Snapshot == s3Sum.Snapshot &&
			slices.Equal(obs3.Daemon.Failing, []string{"build"}) &&
			obs3.Daemon.HeadRunSettlementMatches == 1 &&
			len(obs3.Daemon.HeadRunSteps) == 1 &&
			step3DaemonA.Generation == int64(s2Sum.Generation) &&
			step3DaemonA.Snapshot == s2Sum.Snapshot &&
			len(step3DaemonA.Failing) == 0 &&
			len(step3DaemonA.HeadRunSteps) == 2,
		map[string]any{
			"daemon_pr_b":           obs3.Daemon,
			"daemon_pr_a_unchanged": step3DaemonA,
		},
	)
	verdict.Assert(t, "settlement-3-window-second-pr",
		obs3.Window.Present && !obs3.Window.Unread &&
			obs3.Window.Generation == s3Sum.Generation &&
			obs3.Window.Snapshot == s3Sum.Snapshot &&
			slices.Equal(obs3.Window.FailedChecks, []string{"build"}) &&
			step3WindowA.Present &&
			step3WindowA.Generation == s2Sum.Generation &&
			step3WindowA.Snapshot == s2Sum.Snapshot &&
			len(step3WindowA.FailedChecks) == 0,
		map[string]any{
			"window_pr_b":           obs3.Window,
			"window_pr_a_unchanged": step3WindowA,
		},
	)
	ledger = append(ledger, readersLedgerEntry{Step: "step-3-second-pr-same-sha", Kind: "intermediate_observation", Observation: obs3})

	// Step 4: Duplicate delivery of the exact actual envelope bytes & EventID of S2.
	s2Stored, err := js.GetMsg(bus.Stream, s2Msg.Sequence)
	if err != nil {
		t.Fatalf("read stored S2 envelope at seq %d: %v", s2Msg.Sequence, err)
	}
	dupMsg := nats.NewMsg(s2Stored.Subject)
	dupMsg.Data = s2Stored.Data
	dupMsg.Header.Set(nats.MsgIdHdr, "readers-dup-envelope-"+randomHex(t, 8))
	dupAck, err := js.PublishMsg(dupMsg)
	if err != nil {
		t.Fatalf("publish duplicate envelope S2: %v", err)
	}
	if dupAck.Duplicate || dupAck.Sequence <= cursor {
		t.Fatalf("duplicate publish did not create a distinct delivery sequence: ack=%+v cursor=%d", dupAck, cursor)
	}
	cursor = dupAck.Sequence
	// Unchanged rows prove a duplicate drop only once both durable consumers have
	// acknowledged the duplicate's sequence: a consumer short of it, a missing
	// one, or one whose state could not be read leaves the duplicate unconsumed.
	daemonAckErr := readersAwaitConsumerAckFloor(t, stack, readers.Consumer, dupAck.Sequence, 30*time.Second)
	dispatchAckErr := readersAwaitConsumerAckFloor(t, stack, bus.DispatchDeliveryDurable, dupAck.Sequence, 30*time.Second)
	duplicateConsumed := daemonAckErr == nil && dispatchAckErr == nil

	dupDaemonA, err := readers.ReadDaemon(repo, prA, s2Env.EventID, sharedSHA, int64(s2Sum.Generation), s2Sum.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	dupWindowA, err := readers.ReadWindow(repo, prA, sharedSHA)
	if err != nil {
		t.Fatal(err)
	}
	daemonLoggedDup := readersLogHasDuplicateDrop(readers.FullLog(), s2Env.EventID)
	daemonSameProcessedAt := obs2.Daemon.ProcessedAt != nil && dupDaemonA.ProcessedAt != nil &&
		dupDaemonA.ProcessedAt.Equal(*obs2.Daemon.ProcessedAt)
	windowSameUpdatedAt := obs2.Window.UpdatedAt != nil && dupWindowA.UpdatedAt != nil &&
		dupWindowA.UpdatedAt.Equal(*obs2.Window.UpdatedAt)
	verdict.Assert(t, "duplicate-envelope-once-only",
		duplicateConsumed &&
			dupDaemonA.ProcessedEventCount == 1 &&
			daemonSameProcessedAt &&
			daemonLoggedDup &&
			dupDaemonA.HeadRunSettlementMatches == 1 &&
			len(dupDaemonA.HeadRunSteps) == 2 &&
			dupWindowA.Present &&
			dupWindowA.Generation == s2Sum.Generation &&
			dupWindowA.Snapshot == s2Sum.Snapshot &&
			windowSameUpdatedAt,
		map[string]any{
			"duplicate_sequence":                dupAck.Sequence,
			"daemon_consumer_ack_floor_error":   readersErrString(daemonAckErr),
			"dispatch_consumer_ack_floor_error": readersErrString(dispatchAckErr),
			"original_sequence":                 s2Msg.Sequence,
			"event_id":                          s2Env.EventID,
			"daemon_processed_count":            dupDaemonA.ProcessedEventCount,
			"daemon_processed_at_before":        obs2.Daemon.ProcessedAt,
			"daemon_processed_at_after":         dupDaemonA.ProcessedAt,
			"daemon_logged_duplicate":           daemonLoggedDup,
			"daemon_head_run_steps":             len(dupDaemonA.HeadRunSteps),
			"window_updated_at_before":          obs2.Window.UpdatedAt,
			"window_updated_at_after":           dupWindowA.UpdatedAt,
		},
	)
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-4-duplicate-envelope", Kind: "duplicate_observation",
		Observation: map[string]any{"dup_seq": dupAck.Sequence, "daemon": dupDaemonA, "window": dupWindowA, "daemon_logged_dup": daemonLoggedDup},
	})

	// Step 5: Real WindowReconcile.readChecks proof.
	// Send a non-terminal queued check_run ("lint", id 910005) on PR A@sharedSHA.
	// Processor writes it into envoy_ci_state without publishing any settlement.
	t3 := t2.Add(2 * time.Second)
	queuedBody, queuedDerived := readersDeriveCheckRun(t, createdTpl, repo, owner, name, prA, sharedSHA, 910005, "lint", "queued", "", t3)
	queuedDelivery := "readers-s5-queued-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, queuedDelivery, "check_run", queuedBody); status != 200 {
		t.Fatalf("step 5 queued check_run answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-5-window-reconcile", Kind: "webhook_send", DeliveryID: queuedDelivery,
		Event: "check_run", HTTPStatus: 200, Template: createdRel,
		TemplateSHA: createdSHA, Derived: queuedDerived,
	})

	var ciState cistore.State
	if !testwait.Holds(waitBound(t, 30*time.Second), 100*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		st, present, err := ciReader.Head(ctx, owner, name, strconv.Itoa(prA), sharedSHA)
		if err != nil || !present {
			return false
		}
		check, ok := st.Checks["lint"]
		if !ok || check.CheckRunID != 910005 {
			return false
		}
		ciState = st
		return true
	}) {
		t.Fatalf("processor did not record queued lint run into envoy_ci_state\nprocessor:\n%s", stack.Processor().LogTail(80))
	}

	// Wake Dispatch WindowReconcile.Refresh via a real approving review webhook.
	reviewBody, reviewDerived := readersDeriveReview(t, reviewTpl, repo, owner, name, prA, sharedSHA, 70001, "readers-reviewer-2", "approved", t3.Add(time.Second))
	reviewDelivery := "readers-s5-review-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, reviewDelivery, "pull_request_review", reviewBody); status != 200 {
		t.Fatalf("step 5 review webhook answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-5-window-reconcile", Kind: "webhook_send", DeliveryID: reviewDelivery,
		Event: "pull_request_review", HTTPStatus: 200, Template: reviewRel,
		TemplateSHA: reviewSHA, Derived: reviewDerived,
	})

	var reconcileWindow ReadersWindowState
	reconcileObserved := testwait.Holds(waitBound(t, 45*time.Second), 150*time.Millisecond, func() bool {
		w, err := readers.ReadWindow(repo, prA, sharedSHA)
		if err != nil || !w.Present || w.Unread {
			return false
		}
		reconcileWindow = w
		return readersHasCheckRun(w.CheckRuns, "lint", 910005, "")
	})
	// An inspection of the stream that could not read it whole is no proof that
	// nothing was published.
	unsettledPublished, unsettledErr := readersHasSettlementAfter(t, stack, cursor, repo, prA, sharedSHA)
	noUnsettledEnvelope := unsettledErr == nil && !unsettledPublished
	daemonStillAtS2, err := readers.ReadDaemon(repo, prA, s2Env.EventID, sharedSHA, int64(s2Sum.Generation), s2Sum.Snapshot)
	if err != nil {
		t.Fatal(err)
	}

	// Finish with a completed rerun of lint (id 910006, success) so both readers
	// converge cleanly on settlement S4 (generation 3).
	t4 := t3.Add(3 * time.Second)
	lintDoneBody, lintDoneDerived := readersDeriveCheckRun(t, completedTpl, repo, owner, name, prA, sharedSHA, 910006, "lint", "completed", "success", t4)
	lintDoneDelivery := "readers-s5-lint-done-" + randomHex(t, 6)
	if status := stack.SendGitHub(t, lintDoneDelivery, "check_run", lintDoneBody); status != 200 {
		t.Fatalf("step 5 completed lint check_run answered HTTP %d", status)
	}
	ledger = append(ledger, readersLedgerEntry{
		Step: "step-5-window-reconcile", Kind: "webhook_send", DeliveryID: lintDoneDelivery,
		Event: "check_run", HTTPStatus: 200, Template: completedRel,
		TemplateSHA: completedSHA, Derived: lintDoneDerived,
	})

	s4Msg, s4Env, _, s4Sum := readersAwaitSettlement(t, stack, cursor, repo, prA, sharedSHA, 910006)
	obs4 := readers.Await(t, s4Env, s4Msg.Sequence)
	s4StepsInOrder := len(obs4.Daemon.HeadRunSteps) == 3 &&
		obs4.Daemon.HeadRunSteps[0].Generation == int64(s1Sum.Generation) &&
		obs4.Daemon.HeadRunSteps[1].Generation == int64(s2Sum.Generation) &&
		obs4.Daemon.HeadRunSteps[2].Generation == int64(s4Sum.Generation) &&
		obs4.Daemon.HeadRunSteps[2].Snapshot == s4Sum.Snapshot

	verdict.Assert(t, "window-reconcile-read-checks",
		reconcileObserved &&
			noUnsettledEnvelope &&
			daemonStillAtS2.Generation == int64(s2Sum.Generation) &&
			obs4.Daemon.ProcessedEventCount == 1 &&
			obs4.Daemon.Generation == int64(s4Sum.Generation) &&
			s4StepsInOrder &&
			obs4.Window.Present && !obs4.Window.Unread &&
			readersHasCheckRun(obs4.Window.CheckRuns, "lint", 910006, "success") &&
			len(obs4.Window.FailedChecks) == 0,
		map[string]any{
			"ci_record_generation_before_settle": ciState.Generation,
			"reconcile_observed_unsettled_lint":  reconcileObserved,
			"no_unsettled_envelope_published":    noUnsettledEnvelope,
			"unsettled_envelope_read_error":      readersErrString(unsettledErr),
			"reconcile_window_row":               reconcileWindow,
			"daemon_before_s4_generation":        daemonStillAtS2.Generation,
			"final_s4_observation":               obs4,
		},
	)
	ledger = append(ledger, readersLedgerEntry{Step: "step-5-window-reconcile", Kind: "intermediate_observation", Observation: obs4})
}

func readersCommittedDigests(t testing.TB, dir string) map[string]string {
	t.Helper()
	sourcesPath := filepath.Join(dir, "SOURCES.md")
	raw, err := os.ReadFile(sourcesPath)
	if err != nil {
		t.Fatalf("read %s: %v", sourcesPath, err)
	}
	digests := make(map[string]string)
	var current string
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimRight(line, "\r\n")
		if name, ok := strings.CutPrefix(line, "### "); ok {
			current = strings.TrimSpace(name)
			continue
		}
		if strings.HasPrefix(line, "#") {
			current = ""
			continue
		}
		if current == "" {
			continue
		}
		rest, ok := strings.CutPrefix(line, "- Committed SHA256: ")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if !strings.HasPrefix(rest, "`") || !strings.HasSuffix(rest, "`") {
			t.Fatalf("%s section %s has malformed Committed SHA256 line %q", sourcesPath, current, line)
		}
		digest := strings.TrimSuffix(strings.TrimPrefix(rest, "`"), "`")
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != sha256.Size || strings.ToLower(digest) != digest {
			t.Fatalf("%s section %s has invalid Committed SHA256 %q", sourcesPath, current, digest)
		}
		if _, dup := digests[current]; dup {
			t.Fatalf("%s section %s defines Committed SHA256 more than once", sourcesPath, current)
		}
		digests[current] = digest
	}
	return digests
}

func readersLoadVerifiedFixture(t testing.TB, envoyDir, relPath string, committed map[string]string) ([]byte, string, string) {
	t.Helper()
	wantSHA, ok := committed[filepath.Base(relPath)]
	if !ok {
		t.Fatalf("recorded SOURCES.md has no Committed SHA256 entry for %s", filepath.Base(relPath))
	}
	full := filepath.Join(envoyDir, relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read recorded fixture %s: %v", relPath, err)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != wantSHA {
		t.Fatalf("recorded fixture %s sha256 = %s, want %s", relPath, got, wantSHA)
	}
	return data, relPath, got
}

func readersDeriveCheckRun(t testing.TB, template []byte, repo, owner, name string, prNumber int, sha string, runID int64, checkName, status, conclusion string, at time.Time) ([]byte, map[string]any) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(template, &doc); err != nil {
		t.Fatalf("decode check_run template: %v", err)
	}
	action := "completed"
	if status != "completed" {
		action = "created"
	}
	doc["action"] = action
	repoMap := doc["repository"].(map[string]any)
	repoMap["full_name"] = repo
	repoMap["name"] = name
	repoMap["owner"].(map[string]any)["login"] = owner

	run := doc["check_run"].(map[string]any)
	run["id"] = runID
	run["name"] = checkName
	run["head_sha"] = sha
	run["status"] = status
	run["started_at"] = at.Format(time.RFC3339)
	run["html_url"] = fmt.Sprintf("https://example.invalid/%s/runs/%d", repo, runID)
	if conclusion == "" {
		run["conclusion"] = nil
		run["completed_at"] = nil
	} else {
		run["conclusion"] = conclusion
		run["completed_at"] = at.Format(time.RFC3339)
	}
	prEntry := map[string]any{
		"number": prNumber,
		"head": map[string]any{
			"ref":  fmt.Sprintf("native-readers-%d", prNumber),
			"sha":  sha,
			"repo": map[string]any{"name": name},
		},
		"base": map[string]any{
			"ref":  "main",
			"sha":  readersBaseSHA,
			"repo": map[string]any{"name": name},
		},
	}
	run["pull_requests"] = []any{prEntry}
	if suite, ok := run["check_suite"].(map[string]any); ok {
		suite["head_sha"] = sha
		suite["head_branch"] = fmt.Sprintf("native-readers-%d", prNumber)
		suite["status"] = status
		if conclusion == "" {
			suite["conclusion"] = nil
		} else {
			suite["conclusion"] = conclusion
		}
		suite["pull_requests"] = []any{prEntry}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode derived check_run: %v", err)
	}
	return out, map[string]any{
		"action": action, "repo": repo, "pr_number": prNumber, "head_sha": sha,
		"check_run_id": runID, "check_name": checkName, "status": status, "conclusion": conclusion,
	}
}

func readersDeriveReview(t testing.TB, template []byte, repo, owner, name string, prNumber int, sha string, reviewID int64, author, state string, submittedAt time.Time) ([]byte, map[string]any) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(template, &doc); err != nil {
		t.Fatalf("decode review template: %v", err)
	}
	doc["action"] = "submitted"
	repoMap := doc["repository"].(map[string]any)
	repoMap["full_name"] = repo
	repoMap["name"] = name
	repoMap["owner"].(map[string]any)["login"] = owner

	review := doc["review"].(map[string]any)
	review["id"] = reviewID
	review["state"] = state
	review["commit_id"] = sha
	review["submitted_at"] = submittedAt.Format(time.RFC3339)
	review["body"] = "native readers approval to wake window reconcile"
	review["user"].(map[string]any)["login"] = author

	pr := doc["pull_request"].(map[string]any)
	pr["number"] = prNumber
	pr["head"].(map[string]any)["sha"] = sha
	pr["head"].(map[string]any)["ref"] = fmt.Sprintf("native-readers-%d", prNumber)

	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode derived review: %v", err)
	}
	return out, map[string]any{
		"action": "submitted", "repo": repo, "pr_number": prNumber, "head_sha": sha,
		"review_id": reviewID, "author": author, "state": state,
	}
}

// readersAwaitSettlement scans the stream after afterSeq for the head's checks
// settlement. Its cursor passes a sequence only once that sequence was read or
// the stream answered that it holds no message there: any other failed read
// ends the poll at that sequence, the next poll reads it again, and a wait that
// ends on such a read names its error.
func readersAwaitSettlement(t testing.TB, stack *Stack, afterSeq uint64, repo string, number int, sha string, minCheckRunID uint64) (*nats.RawStreamMsg, contracts.Envelope, map[string]json.RawMessage, cistore.Summary) {
	t.Helper()
	_, js := stack.Provisioning(t)
	wantNum := strconv.Itoa(number)
	var foundMsg *nats.RawStreamMsg
	var foundEnv contracts.Envelope
	var foundRaw map[string]json.RawMessage
	var foundSum cistore.Summary
	var readErr error
	next := afterSeq + 1
	ok := testwait.Holds(waitBound(t, 60*time.Second), 150*time.Millisecond, func() bool {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			readErr = fmt.Errorf("read %s stream info: %w", bus.Stream, err)
			return false
		}
		readErr = nil
		if next < info.State.FirstSeq {
			next = info.State.FirstSeq
		}
		for ; next > 0 && next <= info.State.LastSeq; next++ {
			msg, err := js.GetMsg(bus.Stream, next)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				readErr = fmt.Errorf("read %s seq %d: %w", bus.Stream, next, err)
				return false
			}
			var env contracts.Envelope
			if json.Unmarshal(msg.Data, &env) != nil || env.Payload == "" {
				continue
			}
			var raw map[string]json.RawMessage
			if json.Unmarshal([]byte(env.Payload), &raw) != nil {
				continue
			}
			var sum cistore.Summary
			if json.Unmarshal([]byte(env.Payload), &sum) != nil {
				continue
			}
			if sum.Kind != "checks" || sum.Repo != repo || sum.Number != wantNum || sum.SHA != sha {
				continue
			}
			if minCheckRunID > 0 {
				matchedID := false
				for _, run := range sum.CheckRuns {
					if run.ID >= minCheckRunID {
						matchedID = true
						break
					}
				}
				if !matchedID {
					continue
				}
			}
			foundMsg, foundEnv, foundRaw, foundSum = msg, env, raw, sum
			return true
		}
		return false
	})
	if !ok || foundMsg == nil {
		t.Fatalf("no settlement envelope published after seq %d for %s#%d@%s (min_run=%d, last read error %q)\nprocessor:\n%s\nreceiver:\n%s",
			afterSeq, repo, number, sha, minCheckRunID, readersErrString(readErr), stack.Processor().LogTail(80), stack.Receiver().LogTail(40))
	}
	return foundMsg, foundEnv, foundRaw, foundSum
}

// readersHasSettlementAfter reports whether the stream holds a checks settlement
// of the head after afterSeq. Only a sequence the stream answers holds no
// message is passed unread: any other failed read, of the stream's state or of
// one sequence, returns its error, since an inspection that did not read every
// sequence proves nothing absent.
func readersHasSettlementAfter(t testing.TB, stack *Stack, afterSeq uint64, repo string, number int, sha string) (bool, error) {
	t.Helper()
	_, js := stack.Provisioning(t)
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return false, fmt.Errorf("read %s stream info: %w", bus.Stream, err)
	}
	wantNum := strconv.Itoa(number)
	start := max(afterSeq+1, info.State.FirstSeq)
	for seq := start; seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read %s seq %d: %w", bus.Stream, seq, err)
		}
		var env contracts.Envelope
		if json.Unmarshal(msg.Data, &env) != nil || env.Payload == "" {
			continue
		}
		var sum cistore.Summary
		if json.Unmarshal([]byte(env.Payload), &sum) != nil {
			continue
		}
		if sum.Kind == "checks" && sum.Repo == repo && sum.Number == wantNum && sum.SHA == sha {
			return true, nil
		}
	}
	return false, nil
}

// readersAwaitConsumerAckFloor waits until durable has acknowledged the stream
// through seq and holds nothing pending or awaiting acknowledgement, and returns
// nil only then. A consumer whose state could not be read, a missing one
// included, never counts as having consumed: the error names that read, or the
// last state read.
func readersAwaitConsumerAckFloor(t testing.TB, stack *Stack, durable string, seq uint64, bound time.Duration) error {
	t.Helper()
	_, js := stack.Provisioning(t)
	var info *nats.ConsumerInfo
	var readErr error
	if testwait.Holds(waitBound(t, bound), 100*time.Millisecond, func() bool {
		info, readErr = js.ConsumerInfo(bus.Stream, durable)
		return readErr == nil && info != nil && info.AckFloor.Stream >= seq && info.NumPending == 0 && info.NumAckPending == 0
	}) {
		return nil
	}
	if readErr != nil || info == nil {
		return fmt.Errorf("consumer %s did not reach ack floor %d within %s: read its state: %v", durable, seq, bound, readErr)
	}
	return fmt.Errorf("consumer %s did not reach ack floor %d within %s: ack floor %d, %d pending, %d awaiting acknowledgement",
		durable, seq, bound, info.AckFloor.Stream, info.NumPending, info.NumAckPending)
}

func readersHasCheckRun(runs []cistore.CheckRunRef, name string, id uint64, conclusion string) bool {
	for _, run := range runs {
		if run.Name == name && run.ID == id && run.Conclusion == conclusion {
			return true
		}
	}
	return false
}

func readersLogHasDuplicateDrop(logText, eventID string) bool {
	for line := range strings.Lines(logText) {
		if strings.Contains(line, "an intake fact was delivered again and dropped as already applied") &&
			strings.Contains(line, eventID) {
			return true
		}
	}
	return false
}

func readersErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func readersExportStackArtifacts(t testing.TB, stack *Stack, readers *Readers, dir string, templates map[string]any, ledger []readersLedgerEntry) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("create stack artifacts dir: %v", err)
		return
	}
	for _, prog := range []*Program{stack.Receiver(), stack.Processor(), stack.Dispatch()} {
		if prog == nil {
			continue
		}
		// Program.LogTail already redacts stack secrets, Postgres URLs and JWTs;
		// readers.sanitize additionally scrubs PEM blocks and bearer headers.
		cleaned := readers.sanitize(prog.LogTail(100000))
		if err := os.WriteFile(filepath.Join(dir, prog.Name+".log"), []byte(cleaned+"\n"), 0o600); err != nil {
			t.Errorf("export sanitized %s.log: %v", prog.Name, err)
		}
	}
	var stackProvenance any
	if raw, err := os.ReadFile(filepath.Join(stack.FixtureDir, "PROVENANCE.json")); err == nil {
		_ = json.Unmarshal(raw, &stackProvenance)
	}
	writeJSON(t, filepath.Join(dir, "provenance.json"), map[string]any{
		"stack_fixture_provenance": stackProvenance,
		"recorded_templates":       templates,
	})
	writeJSON(t, filepath.Join(dir, "ledger.json"), ledger)
}
