//go:build natslive

package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The full-store phase on a three-server cluster running fanoutproto, on each arm, with hold and
// drain_bound in seconds and a Batch of 4. The event reads ENVOY_MAILBOXES discarding new writes and
// lowers its byte limit to its stored bytes, so a copy is refused; through the hold its first
// sequence and its deleted sequences stay as before the edit, and its metadata and allow_atomic
// survive both edits; the burst gives each partition its windows of sources above the checkpoint
// that gates its copies; then the limit is back, the backlog drains with every checkpoint past the
// last source, and the guard finds no sequence gone that fanoutproto's traced requests did not
// delete. The guard row deletes two copies from ENVOY_MAILBOXES as a replica's delete takes one: the
// guard excuses the one a traced request deleted and refuses the other, naming it. With
// fanoutproto's connections withheld past a drain_bound shorter than the drain, the drain ends
// unfinished with sources above the checkpoints, and each delivery of the burst with no frame is
// owed, none lost. Where the drain ends early, a frame of a source stored just after it, delayed on
// its session's connection, arrives before the phase's settle ends, with nothing lost.
func TestTheFullStoreEventRefusesThenDrainsWithoutRemovingACopy(t *testing.T) {
	for _, layout := range []string{NativeLayoutScan, NativeLayoutRouter} {
		t.Run(layout, func(t *testing.T) { fullStoreRows(t, NativeSetup{Layout: layout, Partitions: 2}) })
	}
}

func fullStoreRows(t *testing.T, setup NativeSetup) {
	ctx := testwait.Context(t)
	const topic, batch = "notifications.team.full-store", 4
	var sids []string
	for i := 0; len(sids) < int(setup.Partitions); i++ {
		if sid := fmt.Sprintf("ses_full_store_%d", i); native.FanoutPartition(sid, setup.Partitions) == uint32(len(sids)) {
			sids = append(sids, sid)
		}
	}
	sessions := map[string]testnats.CatchupUser{}
	var users []nativeaccounts.Session
	for _, sid := range sids {
		seed, public := testnats.User(t)
		sessions[sid] = testnats.CatchupUser{Seed: seed, Public: public}
		users = append(users, nativeaccounts.Session{ID: sid, NKey: public})
	}
	durables := []string{router.Durable()}
	if setup.Layout == NativeLayoutScan {
		durables = nil
		for p := range setup.Partitions {
			durables = append(durables, scan.Durable(p))
		}
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: setup.Partitions, Sessions: users})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(ctx, operators.Conn, setup, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	// fanoutproto dials each server through a recording delay proxy, which keeps its requests, its
	// message deletes among them, before a gate that can withhold its connections.
	var recorders []*DelayProxy
	var gates []*testnats.Proxy
	var urls []string
	for _, server := range rig.URLs() {
		gate := testnats.StartProxy(t, server)
		gated, err := url.Parse(gate.URL())
		if err != nil {
			t.Fatal(err)
		}
		recorder, err := StartDelayProxy("127.0.0.1:0", gated.Host, 0)
		if err != nil {
			t.Fatal(err)
		}
		recorder.Record()
		t.Cleanup(func() { _ = recorder.Close() })
		recorders, gates, urls = append(recorders, recorder), append(gates, gate), append(urls, "nats://"+recorder.Addr())
	}
	startFanoutProto(t, rig, setup, urls, fanoutBatchSetting+"="+strconv.Itoa(batch))
	sessionProxy := testnats.StartProxy(t, rig.URLs()[2])
	ledger := newNativeLedger(map[string][]string{})
	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live: func(sid, ctx string) (*nats.Conn, error) {
			prefix, err := native.SessionReplyPrefix(sid, ctx)
			if err != nil {
				return nil, err
			}
			conn, err := testnats.AwaitConnectSeed(t, sessionProxy.URL(), "", append(sessions[sid].Options(t), nats.CustomInboxPrefix(prefix))...)
			if err == nil {
				t.Cleanup(conn.Close)
			}
			return conn, err
		},
		Stores: operators.Conn, Project: nativeTestProject,
	})
	if err != nil {
		t.Fatalf("the native operations: %v", err)
	}
	driver, err := NewNativeSessions(NativeSessionsConfig{Ops: ops, Seed: 20903, Registered: ledger.Registered, Retired: ledger.Retired})
	if err != nil {
		t.Fatalf("the native driver: %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	for _, sid := range sids {
		if err := driver.StartSession(ctx, SessionSpec{ID: sid, Topics: []string{topic}, Policy: AnswerPolicy{DoneShare: 1}}); err != nil {
			t.Fatalf("start %s: %v", sid, err)
		}
	}
	if err := driver.PublishTopic(ctx, sids[0], topic, "before the full-store phase"); err != nil {
		t.Fatalf("publish before the phase: %v", err)
	}
	framed := func(seq uint64) map[string]bool {
		got := map[string]bool{}
		for _, f := range driver.Transcripts() {
			if seq == 0 || f.StreamSeq == seq {
				got[f.SessionID] = true
			}
		}
		return got
	}
	testwait.Eventually(t, "each session's frame before the phase", func() bool { return len(framed(0)) == len(sids) })

	var storedMu sync.Mutex
	var stored []StoredMessage
	js := operators.JetStream(bus.Stream)
	publish := func(ctx context.Context, subject string) (uint64, error) {
		id := fmt.Sprintf("full-store-%d", time.Now().UnixNano())
		ack, err := js.Publish(ctx, subject, workloadRaw(listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id, Topic: subject, DedupeKey: id, IssuedAt: time.Now().UnixMilli()}))
		if err != nil {
			return 0, err
		}
		storedMu.Lock()
		stored = append(stored, StoredMessage{StreamSeq: ack.Sequence, Subject: subject, StoredAt: time.Now().UTC()})
		storedMu.Unlock()
		return ack.Sequence, nil
	}
	newStore := func(hold, bound time.Duration) *fullStore {
		return &fullStore{conn: operators.Conn, publish: publish, reach: func(string) []uint32 { return []uint32{0, 1} }, subjects: []string{topic},
			partitions: setup.Partitions, router: setup.Layout == NativeLayoutRouter, batch: batch, hold: hold, drainBound: bound}
	}
	deleted := map[uint64]bool{}
	traced := func(context.Context) (map[uint64]bool, error) {
		for _, r := range recorders {
			for _, req := range r.Take(true) {
				if req.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream && req.Seq > 0 {
					deleted[req.Seq] = true
				}
			}
		}
		return maps.Clone(deleted), nil
	}
	mailboxes := func() (FullStoreStreamRead, map[string]json.RawMessage) {
		read, config, _, err := readFullStoreStream(ctx, operators.Conn(native.MailboxStream), native.MailboxStream)
		if err != nil {
			t.Fatal(err)
		}
		return read, config
	}
	// kept is what the edits must keep of the configuration: its metadata but the server's own
	// _nats. keys, and allow_atomic.
	kept := func(config map[string]json.RawMessage) string {
		var metadata map[string]string
		_ = json.Unmarshal(config["metadata"], &metadata)
		maps.DeleteFunc(metadata, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
		return string(workloadRaw(metadata)) + " allow_atomic " + string(config["allow_atomic"])
	}
	_, provisioned := mailboxes()
	if !strings.Contains(kept(provisioned), bus.StreamIDMetadataKey) {
		t.Fatalf("the setup's %s keeps %s, no stream identity in its metadata", native.MailboxStream, kept(provisioned))
	}

	full := newStore(3*time.Second, time.Minute)
	t.Run("the event refuses copies, then raises the limit and drains", func(t *testing.T) {
		if err := full.fill(ctx); err != nil {
			t.Fatalf("the fill: %v", err)
		}
		held, config := mailboxes()
		if full.record.Discard != "new" || full.record.LoweredTo == 0 || string(config["max_bytes"]) != strconv.FormatUint(full.record.LoweredTo, 10) {
			t.Errorf("the edit reads discard %q and sets max_bytes %s, want discard new and the stored bytes %d", full.record.Discard, config["max_bytes"], full.record.LoweredTo)
		}
		if kept(config) != kept(provisioned) {
			t.Errorf("the lowering edit keeps %s, want %s", kept(config), kept(provisioned))
		}
		if _, err := operators.JetStream(native.MailboxStream).Publish(ctx, "notifications.envoy.mailbox.full-store-probe", []byte("probe")); err == nil ||
			!strings.Contains(err.Error(), "maximum bytes exceeded") {
			t.Errorf("a copy into the full stream answers %v, want its refusal: maximum bytes exceeded", err)
		}
		if before := full.record.Before[0]; held.FirstSeq != before.FirstSeq || !bytes.Equal(workloadRaw(held.Deleted), workloadRaw(before.Deleted)) {
			t.Errorf("%s held first sequence %d and deleted %v through the hold, want %d and %v as before the edit", native.MailboxStream, held.FirstSeq, held.Deleted, before.FirstSeq, before.Deleted)
		}
		for p, n := range full.record.Burst {
			if n < fullStoreBurstWindows*batch {
				t.Errorf("the burst gave partition %s %d sources, want at least %d", p, n, fullStoreBurstWindows*batch)
			}
		}
		drain, err := full.drain(ctx, workloadSleep)
		if err != nil {
			t.Fatalf("the drain: %v", err)
		}
		if _, config := mailboxes(); string(config["max_bytes"]) != strconv.Itoa(64<<20) || kept(config) != kept(provisioned) {
			t.Errorf("the raise sets max_bytes %s and keeps %s, want the provisioned %d and %s", config["max_bytes"], kept(config), 64<<20, kept(provisioned))
		}
		if !drain.Finished || !full.record.DrainFinished || full.record.SourcesAbove != 0 || lowestCheckpoint(drain.Checkpoints, drain.Router) < full.record.LastSource {
			t.Errorf("the drain is %+v with %d sources above, want every checkpoint past the last source %d", drain, full.record.SourcesAbove, full.record.LastSource)
		}
		for p, n := range full.record.Backlog {
			if n < fullStoreBurstWindows*batch {
				t.Errorf("partition %s's backlog at the drain's start is %d of the burst's sources, want at least %d", p, n, fullStoreBurstWindows*batch)
			}
		}
		if full.record.M == nil || *full.record.M == 0 {
			t.Errorf("the drain's checkpoint commits are %v, want M above 0", full.record.Commits)
		}
		if err := full.guard(ctx, traced); err != nil || full.record.Guard == nil || *full.record.Guard != "passed" {
			t.Errorf("the guard answers %v, gone %+v, want no sequence gone but those traced deletes took", err, full.record.Gone)
		}
	})
	t.Run("the guard refuses a sequence no traced request deleted", func(t *testing.T) {
		state, _ := mailboxes()
		excused, refused := state.LastSeq-2, state.LastSeq-1
		for _, seq := range []uint64{excused, refused} {
			if err := nativeAPI(ctx, operators.Conn(native.MailboxStream), "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream, map[string]any{"seq": seq}, nil); err != nil {
				t.Fatalf("delete %d from %s: %v", seq, native.MailboxStream, err)
			}
		}
		err := full.guard(ctx, func(ctx context.Context) (map[uint64]bool, error) {
			deletes, err := traced(ctx)
			deletes[excused] = true
			return deletes, err
		})
		want := fmt.Sprintf("%s lost sequence %d", native.MailboxStream, refused)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), fmt.Sprintf("sequence %d ", excused)) {
			t.Errorf("the guard answers %v, want its refusal of %d alone (%s)", err, refused, want)
		}
		for _, g := range full.record.Gone {
			if g.Stream != native.MailboxStream {
				continue
			}
			if !bytes.Contains(workloadRaw(g.Gone), []byte(strconv.FormatUint(refused, 10))) || !bytes.Contains(workloadRaw(g.Excused), []byte(strconv.FormatUint(excused, 10))) ||
				bytes.Contains(workloadRaw(g.Excused), []byte(strconv.FormatUint(refused, 10))) {
				t.Errorf("the guard's gone sequences are %+v, want %d gone and excused and %d gone and not", g, excused, refused)
			}
		}
	})
	t.Run("a drain its bound ends owes the sources above the checkpoints", func(t *testing.T) {
		owing := newStore(2*time.Second, 3*time.Second)
		storedMu.Lock()
		mark := len(stored)
		storedMu.Unlock()
		for _, gate := range gates {
			gate.Freeze()
		}
		err := owing.fill(ctx)
		var drain FullStoreDrain
		if err == nil {
			drain, err = owing.drain(ctx, workloadSleep)
		}
		for _, gate := range gates {
			gate.Restore()
		}
		if err != nil {
			t.Fatalf("the phase: %v", err)
		}
		if drain.Finished || owing.record.DrainFinished || owing.record.SourcesAbove == 0 {
			t.Errorf("the drain is %+v with %d sources above, want it unfinished with sources above the checkpoints", drain, owing.record.SourcesAbove)
		}
		storedMu.Lock()
		burst := append([]StoredMessage(nil), stored[mark:]...)
		storedMu.Unlock()
		counts := (DeliveryAccounting{Owed: func(l LostDelivery) bool { return drain.owes(l, setup.Partitions) }}).CountStorageToReceipt(burst, ledger, driver.Transcripts(), nil)
		if counts.Owed == nil || *counts.Owed == 0 || counts.Lost != 0 {
			t.Errorf("the burst's count is %+v, want deliveries owed and none lost", counts)
		}
		testwait.Eventually(t, "the withheld backlog to drain once the gates restore", func() bool {
			checkpoints, router, err := owing.checkpoints(ctx)
			return err == nil && lowestCheckpoint(checkpoints, router) >= owing.record.LastSource
		})
	})
	t.Run("a frame after an early drain arrives within the settle", func(t *testing.T) {
		early := newStore(time.Second, time.Minute)
		if err := early.fill(ctx); err != nil {
			t.Fatalf("the fill: %v", err)
		}
		drain, err := early.drain(ctx, workloadSleep)
		if err != nil || !drain.Finished {
			t.Fatalf("the drain is %+v (%v), want it finished early", drain, err)
		}
		sessionProxy.SetLatency(4 * time.Second)
		defer sessionProxy.SetLatency(0)
		seq, err := publish(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		ended := time.Now()
		until := fullStoreSettleUntil(drain, ended, 10*time.Second)
		storedMu.Lock()
		last := []StoredMessage{stored[len(stored)-1]}
		storedMu.Unlock()
		count := func() StorageToReceiptSummary {
			return (DeliveryAccounting{Owed: func(l LostDelivery) bool { return drain.owes(l, setup.Partitions) }}).CountStorageToReceipt(last, ledger, driver.Transcripts(), nil)
		}
		for count().Lost > 0 && time.Now().Before(until) {
			testwait.Pause(100 * time.Millisecond)
		}
		if counts := count(); counts.Lost != 0 || counts.Owed == nil || *counts.Owed != 0 || counts.Delivered != len(sids) {
			t.Errorf("the late source %d's count at the settle's end is %+v, want each of %d sessions' frame and nothing lost or owed", seq, counts, len(sids))
		}
		if time.Since(ended) < time.Second {
			t.Errorf("the late frame came %s after the phase's end, want it delayed past the drain's end", time.Since(ended))
		}
	})
}
