//go:build intake_harness && unix

package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

func TestTheIntakeStackTakesTheHandOverAndProcessesEachRoute(t *testing.T) {
	// Not parallel: this smoke builds and starts a complete multi-process stack.
	verdict := NewVerdict("smoke")
	dir := t.TempDir()
	out := os.Getenv("RUN")
	if out == "" {
		out = dir
	}
	// Registered before Start so the verdict includes process/database cleanup
	// failures, and still exists when a prerequisite aborts setup.
	t.Cleanup(func() { verdict.Write(t, filepath.Join(out, "verdict-smoke.json")) })
	stack := Start(t, Options{Dir: dir, Dispatch: true})
	stack.RecordBinaries(t, verdict)
	stopped := stack.AwaitKey(t, bus.WebhookRedeliveryBucket, "stopped")
	taken := stack.AwaitKey(t, bus.IntakeStateBucket, "handover.taken")
	verdict.Assert(t, "dispatch-stopped-marker", stopped.Revision() > 0, map[string]any{"bucket": bus.WebhookRedeliveryBucket, "key": "stopped", "revision": stopped.Revision()})
	verdict.Assert(t, "processor-handover-taken", taken.Revision() > 0, map[string]any{"bucket": bus.IntakeStateBucket, "key": "handover.taken", "revision": taken.Revision()})
	body, err := os.ReadFile(filepath.Join(stack.module, "scripts/fixtures/github/recorded/issues-opened.json"))
	if err != nil {
		t.Fatal(err)
	}
	var githubBody map[string]any
	if err := json.Unmarshal(body, &githubBody); err != nil {
		t.Fatal(err)
	}
	expectedGitHub := func(sender string) contracts.Envelope {
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "issues", Delivery: sender, Body: githubBody}, "")
		if len(items) != 1 || items[0].Payload == "" {
			t.Fatalf("GitHub smoke fixture maps to %d envelopes, want one with a payload", len(items))
		}
		return items[0]
	}
	first := "harness-github-" + randomHex(t, 16)
	status := stack.SendGitHub(t, first, "issues", body)
	verdict.Assert(t, "github-accepted", status == 200, map[string]int{"http_status": status})
	awaitSmokeEnvelope(t, stack, verdict, "github-published", expectedGitHub(first))
	slackID := "harness-slack-" + randomHex(t, 16)
	slackPayload := map[string]any{"type": "event_callback", "team_id": "T" + randomHex(t, 8), "event_id": slackID,
		"event": map[string]any{"type": "app_mention", "user": "U" + randomHex(t, 8), "text": "intake harness smoke", "ts": fmt.Sprintf("%d.000001", time.Now().Unix()), "channel": "C" + randomHex(t, 8)}}
	slackBody, err := json.Marshal(slackPayload)
	if err != nil {
		t.Fatal(err)
	}
	status = stack.SendSlack(t, slackBody)
	verdict.Assert(t, "slack-accepted", status == 200, map[string]int{"http_status": status})
	expectedSlack := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: slackPayload})
	if len(expectedSlack) != 1 || expectedSlack[0].Payload == "" {
		t.Fatalf("Slack smoke body maps to %d envelopes, want one with a payload", len(expectedSlack))
	}
	awaitSmokeEnvelope(t, stack, verdict, "slack-published", expectedSlack[0])
	oldPID := stack.Processor().PID()
	stack.Processor().Kill(t)
	waitStatus, ok := stack.Processor().current.cmd.ProcessState.Sys().(syscall.WaitStatus)
	verdict.Assert(t, "processor-sigkill", ok && waitStatus.Signaled() && waitStatus.Signal() == syscall.SIGKILL, map[string]any{"pid": oldPID, "signal": waitStatus.Signal().String()})
	stack.Processor().Start(t)
	verdict.Assert(t, "processor-restarted", stack.Processor().PID() != oldPID, map[string]int{"previous_pid": oldPID, "current_pid": stack.Processor().PID()})
	second := "harness-github-restarted-" + randomHex(t, 16)
	status = stack.SendGitHub(t, second, "issues", body)
	verdict.Assert(t, "github-after-restart-accepted", status == 200, map[string]int{"http_status": status})
	awaitSmokeEnvelope(t, stack, verdict, "github-after-restart-published", expectedGitHub(second))
}

func awaitSmokeEnvelope(t *testing.T, stack *Stack, verdict *Verdict, id string, expected contracts.Envelope) {
	t.Helper()
	sender, source, topic := expected.SourceEventID, expected.Source, expected.Topic
	_, js := stack.Provisioning(t)
	var envelope contracts.Envelope
	var message *nats.RawStreamMsg
	var last error
	next := uint64(0)
	found := testwait.Holds(waitBound(t, 90*time.Second), 100*time.Millisecond, func() bool {
		if !stack.Processor().running() {
			return true
		}
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			last = fmt.Errorf("read %s stream info: %w", bus.Stream, err)
			return false
		}
		if next < info.State.FirstSeq {
			next = info.State.FirstSeq
		}
		for ; next > 0 && next <= info.State.LastSeq; next++ {
			candidate, err := js.GetMsg(bus.Stream, next)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				// Keep next at this sequence so the next bounded poll retries it.
				last = fmt.Errorf("read %s seq %d: %w", bus.Stream, next, err)
				return false
			}
			var item contracts.Envelope
			if err := json.Unmarshal(candidate.Data, &item); err != nil {
				last = err
				continue
			}
			if item.SourceEventID == sender {
				message, envelope = candidate, item
				return true
			}
		}
		return false
	})
	if !found || message == nil {
		verdict.Assert(t, id, false, map[string]any{"source_event_id": sender, "last_error": fmt.Sprint(last)})
		t.Fatalf("%s was not published on %s (last inspection error: %v)\nprocessor:\n%s\nreceiver:\n%s", sender, topic, last, stack.Processor().LogTail(80), stack.Receiver().LogTail(40))
	}
	valid := envelope.Validate() == nil && message.Subject == topic && envelope.Topic == topic &&
		envelope.Source == source && envelope.DedupeKey == expected.DedupeKey &&
		envelope.Payload != "" && envelope.Payload == expected.Payload && envelope.PayloadSummary == expected.PayloadSummary
	verdict.Assert(t, id, valid, map[string]any{"sequence": message.Sequence, "subject": message.Subject, "expected_topic": expected.Topic, "topic": envelope.Topic, "source": envelope.Source, "source_event_id": envelope.SourceEventID, "dedupe_key": envelope.DedupeKey, "payload_bytes": len(envelope.Payload), "payload_matches": envelope.Payload == expected.Payload, "summary_matches": envelope.PayloadSummary == expected.PayloadSummary, "envelope_valid": envelope.Validate() == nil})
}
