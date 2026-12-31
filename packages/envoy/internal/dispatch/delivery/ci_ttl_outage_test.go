package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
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
	if _, err := rig.js.GetMsg(testnatsstream.NotificationsStream, ack.Sequence); err != nil {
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
	raw, err := rig.js.GetMsg(testnatsstream.NotificationsStream, seq)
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
	if _, err := rig.js.UpdateConsumer(testnatsstream.NotificationsStream, &legacy); err != nil {
		t.Fatal(err)
	}
	run := runSeed{id: 991, suite: 1991, sha: repairSHA(99), status: "completed", conclusion: "success", at: time.Now().UTC()}
	seq := publishTTLCheck(t, rig, run, "pending-at-filter-upgrade", "2m")
	receipt := publishTTLReceipt(t, rig, contracts.GithubCheckRun, seq)
	before := testwait.Until(t, "the legacy durable to count the pending copy", func() (*natsgo.ConsumerInfo, bool) {
		read := rig.consumer()
		return read, read.NumPending >= 1
	})
	if before.NumPending != 1 || slices.Contains(before.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) {
		t.Fatalf("legacy durable: %+v; want the pending copy but not the receipt filter", before)
	}
	stream, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream before the filter upgrade: %v", err)
	}
	if stream.State.Msgs != 2 {
		t.Fatalf("the notification stream holds %d messages before the filter upgrade, want one copy and one receipt", stream.State.Msgs)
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
			_, err := rig.js.GetMsg(testnatsstream.NotificationsStream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
		if seq == raw {
			if _, err := rig.js.GetMsg(testnatsstream.NotificationsStream, receipt); err != nil {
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
