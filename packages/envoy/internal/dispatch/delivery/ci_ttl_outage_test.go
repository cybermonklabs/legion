package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func publishTTLCheck(t *testing.T, rig *repairRig, run runSeed, delivery, ttl string) uint64 {
	t.Helper()
	return publishTTLRaw(t, rig, ciEnvelope(contracts.GithubCheckRun, delivery, run.delivery("completed")), ttl)
}

func publishTTLRaw(t *testing.T, rig *repairRig, item contracts.Envelope, ttl string) uint64 {
	t.Helper()
	return publishTTLItem(t, rig, item, item.SourceEventID, ttl)
}

func publishTTLItem(t *testing.T, rig *repairRig, item contracts.Envelope, msgID, ttl string) uint64 {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	msg := &natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}, "Nats-TTL": {ttl}}}
	ack, err := rig.js.PublishMsg(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.GetMsg(bus.Stream, ack.Sequence); err != nil {
		t.Fatalf("read %s before expiry: %v", item.SourceEventID, err)
	}
	return ack.Sequence
}

func publishTTLReceipt(t *testing.T, rig *repairRig, kind string, seq uint64) uint64 {
	t.Helper()
	return publishTTLReceiptFor(t, rig, kind, seq, contracts.GitHubCIReceiptTTL.String())
}

func publishTTLReceiptFor(t *testing.T, rig *repairRig, kind string, seq uint64, ttl string) uint64 {
	t.Helper()
	raw, err := rig.js.GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatal(err)
	}
	var copied contracts.Envelope
	var body map[string]any
	if err := json.Unmarshal(raw.Data, &copied); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(copied.Payload), &body); err != nil {
		t.Fatal(err)
	}
	item, err := contracts.GitHubCIReceiptFor(contracts.GithubEnvelopeInput{
		Event: kind, Delivery: copied.SourceEventID, Body: body, EventID: copied.EventID, TraceID: copied.TraceID,
	}, seq)
	if err != nil {
		t.Fatal(err)
	}
	return publishTTLItem(t, rig, item, item.DedupeKey, ttl)
}

func receiptStatusBody(sha, name, state string, at time.Time) string {
	id := 77001
	if state == "failure" {
		id = 77002
	}
	return fmt.Sprintf(`{"id":%d,"sha":%q,"context":%q,"state":%q,"created_at":%q,"repository":{"id":%d,"full_name":%q}}`,
		id, sha, name, state, githubTime(at), repairRepoID, repairRepo)
}

func hasReceiptGap(h cievents.Head, name string) bool {
	return slices.ContainsFunc(h.Missing, func(g cievents.Gap) bool { return g.Reason == cievents.GapCICopyNotApplied && g.Name == name })
}

func TestCIReceiptFilterUpgradeKeepsPendingCopies(t *testing.T) {
	t.Parallel()
	rig := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true})
	original := rig.consumer()
	legacy := original.Config
	legacy.FilterSubjects = slices.DeleteFunc(slices.Clone(legacy.FilterSubjects), func(s string) bool {
		return s == contracts.GitHubCIReceiptFilter
	})
	if _, err := rig.js.UpdateConsumer(bus.Stream, &legacy); err != nil {
		t.Fatal(err)
	}
	run := runSeed{id: 991, suite: 1991, sha: repairSHA(99), status: "completed", conclusion: "success", at: time.Now().UTC()}
	seq := publishTTLCheck(t, rig, run, "pending-at-filter-upgrade", "2m")
	receipt := publishTTLReceipt(t, rig, contracts.GithubCheckRun, seq)
	before := rig.consumer()
	if before.NumPending != 1 || slices.Contains(before.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) {
		t.Fatalf("legacy durable: %+v; want the pending copy but not the receipt filter", before)
	}
	_, stop := rig.start()
	defer stop()
	rig.awaitAckFloor(receipt)
	after := rig.consumer()
	if !after.Created.Equal(original.Created) || !slices.Contains(after.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) ||
		after.AckFloor.Stream < seq || !rig.storedRun(run.id).held {
		t.Fatalf("updated durable or its pending copy was lost: before %+v, after %+v", before, after)
	}
}

func TestCIReceiptBeyondReceiptRetentionDoesNotInventAnObject(t *testing.T) {
	t.Parallel()
	rig := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true})
	_, stop := rig.start()
	rig.awaitBound()
	stop()
	sha := repairSHA(98)
	rig.openHead(98, sha)
	run := runSeed{id: 981, suite: 1981, sha: sha, status: "completed", conclusion: "failure", at: time.Now().UTC()}
	raw := publishTTLCheck(t, rig, run, "whole-window-lost", "2s")
	receipt := publishTTLReceiptFor(t, rig, contracts.GithubCheckRun, raw, "5s")
	for _, seq := range []uint64{raw, receipt} {
		testwait.Until(t, fmt.Sprintf("the broker to drop sequence %d", seq), func() (error, bool) {
			_, err := rig.js.GetMsg(bus.Stream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
		if seq == raw {
			if _, err := rig.js.GetMsg(bus.Stream, receipt); err != nil {
				t.Fatalf("the receipt must outlive the raw copy: %v", err)
			}
		}
	}
	_, stop = rig.start()
	defer stop()
	run.id, run.sha = 982, repairSHA(96)
	rig.deliver(contracts.GithubCheckRun, "resumption-wake", run.delivery("completed"))
	rig.pass(time.Now().Add(25 * time.Hour))
	if head := rig.head(sha); head.Known || len(rig.paths()) != 0 {
		t.Fatalf("out-of-window object became known or was fetched: %+v, %v", head, rig.paths())
	}
}

func TestCIReceiptWindowLossBehindRetainedNonCIAlertsOnFirstWatch(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL, true)
	ctx := t.Context()
	intake := newCIIntake(r.tuning, r.publisher.Bus, r.pool, nil, r.registry, nil)
	watch := func() {
		t.Helper()
		if err := intake.watch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Age the persisted clocks rather than waiting a day. Only JetStream, using short TTLs
	// on the two test messages, removes the copy and receipt.
	agePosition := func(appliedAt, behindSince time.Time) {
		t.Helper()
		tag, err := r.pool.Exec(ctx, `update ci_event_positions
			set last_applied_published_at = $1, behind_since = $2
			where durable = $3 and worker = 0 and stream_epoch = $4 and last_applied_seq = $5`,
			appliedAt, behindSince, bus.DispatchCIDurable, r.epoch, int64(r.floor))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("age the persisted intake position: %v, %v", tag, err)
		}
	}
	state := r.stream()
	older, err := r.js.GetMsg(bus.Stream, state.FirstSeq)
	if err != nil || state.FirstSeq >= r.floor || state.MaxAge != 72*time.Hour ||
		older.Subject != stepFPush("unused").Topic {
		t.Fatalf("need the older non-CI push in the 72-hour stream: position=%d, stream=%+v, push=%+v, err=%v",
			r.floor, state, older, err)
	}

	oldApply := state.Now.Add(-25 * time.Hour)
	agePosition(oldApply, state.Now.Add(-time.Minute))
	watch()
	if got := r.coverageAlarms(); got != 0 {
		t.Fatalf("recent quiet coverage with only unrelated traffic and an old apply: got %d alerts, want none", got)
	}

	copyReceipt := r.missedRun(72009, "step-f-outside-receipt-window")
	raw := r.lost[0]
	receipt := publishTTLItem(t, r.repairRig, copyReceipt, copyReceipt.DedupeKey, "6s")
	tail := r.publish(stepFPush("step-f-non-ci-after-missed-copy"))
	agePosition(oldApply, r.stream().Now.Add(-23*time.Hour-55*time.Minute))
	if pending := r.consumer().NumPending; pending == 0 {
		t.Fatal("healthy lag control needs an actual pending CI message")
	}
	watch()
	if got := r.coverageAlarms(); got != 0 {
		t.Fatalf("CI lag within the 24-hour receipt window: got %d alerts, want none", got)
	}

	r.expire(false)
	testwait.Until(t, "stock NATS to expire the receipt", func() (error, bool) {
		_, err := r.js.GetMsg(bus.Stream, receipt)
		return err, errors.Is(err, natsgo.ErrMsgNotFound)
	})
	state = r.stream()
	if state.Epoch != r.epoch || state.FirstSeq != older.Sequence || state.LastSeq != tail ||
		raw <= r.floor || receipt <= raw || tail <= receipt {
		t.Fatalf("need expired CI sequences strictly inside the same stream behind retained non-CI: stream=%+v, position=%d, raw=%d, receipt=%d, tail=%d",
			state, r.floor, raw, receipt, tail)
	}
	if held, _ := r.debts(); held != 0 {
		t.Fatalf("restart must have no surviving receipt in Postgres: got %d", held)
	}
	agePosition(oldApply, state.Now.Add(-24*time.Hour-5*time.Minute))
	watch()
	firstAlerts := r.coverageAlarms()
	if firstAlerts != 1 {
		t.Errorf("first watch just outside the 24-hour receipt window, with both CI messages expired behind a retained non-CI prefix: got %d receipt_window_incomplete alerts, want 1", firstAlerts)
	}
	r.step.Run(ctx, time.Now().Add(time.Minute))
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("unknown coverage cannot authorize any GitHub repair request: got %v", got)
	}
	for _, seq := range []uint64{older.Sequence, tail} {
		if _, err := r.js.GetMsg(bus.Stream, seq); err != nil {
			t.Errorf("unknown coverage cannot authorize deleting retained message %d: %v", seq, err)
		}
	}
	watch()
	if got := r.coverageAlarms(); got != firstAlerts {
		t.Errorf("repair and a repeat watch must not alert again for the same coverage gap: got %d alerts, had %d after the first watch", got, firstAlerts)
	}
}
