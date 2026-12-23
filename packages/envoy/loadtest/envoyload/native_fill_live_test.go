//go:build natslive

package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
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
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The full-store phase on a three-server cluster running fanoutproto, on each arm, with hold and
// drain_bound in seconds and a Batch of 4. The event reads ENVOY_MAILBOXES discarding new writes and
// lowers its byte limit to its stored bytes, so a copy is refused; through the hold its first
// sequence and its deleted sequences stay as before the edit, and its metadata and allow_atomic
// survive both edits; the burst gives each partition its windows of sources above the checkpoint
// that gates its copies, and on the scanning arm each partition's largest count above its
// checkpoint inside the phase, from fanoutproto's window counts, reaches Batch; then the limit is
// back, the backlog drains with every checkpoint past the last source, and the guard finds no
// sequence gone that fanoutproto's traced requests did not delete. The stored-kinds row, with the
// stores held still by withholding fanoutproto's connections and one planted key of no kind,
// counts that key as no kind, the burst's copies inside the phase, and holds the kind bytes of
// ENVOY_MAILBOXES, KV_envoy_fanout_liveness and ENVOY_CONTROL each equal to that store's
// STREAM.INFO bytes. The guard row deletes two copies from ENVOY_MAILBOXES as a replica's delete
// takes one: the guard excuses the one a traced request deleted and refuses the other, naming it.
// With fanoutproto's connections withheld past a drain_bound shorter than the drain, the drain ends
// unfinished with sources above the checkpoints, and each delivery of the burst with no frame is
// owed, none lost. Where the drain ends early, a frame of a source stored just after it, delayed on
// its session's connection, arrives before the phase's settle ends, with nothing lost. With
// fanoutproto's mailbox fence refreshed every two seconds, a refresh due in the hold stores nothing
// on the full stream, and after the raise the retried refresh lands and deletes the version it
// replaced inside the phase, a delete the record traces and the guard excuses.
func TestTheFullStoreEventRefusesThenDrainsWithoutRemovingACopy(t *testing.T) {
	for _, layout := range []string{NativeLayoutScan, NativeLayoutRouter} {
		t.Run(layout, func(t *testing.T) { fullStoreRows(t, NativeSetup{Layout: layout, Partitions: 2}, 0) })
	}
	for _, layout := range []string{NativeLayoutScan, NativeLayoutRouter} {
		t.Run(layout+" fence refresh", func(t *testing.T) { fullStoreRows(t, NativeSetup{Layout: layout, Partitions: 2}, 2*time.Second) })
	}
}

// fanoutFenceRefreshSetting is fanoutproto's benchmark-only interval of its fence refresh.
const fanoutFenceRefreshSetting = "ENVOY_FANOUT_FENCE_REFRESH_EVERY"

// fullStoreRows runs the full-store rows on a cluster of setup's arm; with refresh above 0,
// fanoutproto refreshes its fences every refresh and the refresh row alone runs.
func fullStoreRows(t *testing.T, setup NativeSetup, refresh time.Duration) {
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
	settings := []string{fanoutBatchSetting + "=" + strconv.Itoa(batch)}
	if refresh > 0 {
		settings = append(settings, fanoutFenceRefreshSetting+"="+refresh.String())
	}
	proto := startFanoutProto(t, rig, setup, urls, settings...)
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
		reach := func(string) map[uint32]int { return map[uint32]int{0: 1, 1: 1} }
		return &fullStore{conn: operators.Conn, sources: sourceMaker{publish: publish, reach: reach, subjects: []string{topic}},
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

	if refresh > 0 {
		t.Run("a mailbox-fence refresh due in the hold lands after the raise and deletes the version it replaced", func(t *testing.T) {
			client := &bus.Client{Conn: operators.Conn(native.MailboxStream)}
			fences := func() uint64 {
				var last uint64
				for p := range setup.Partitions {
					msg, err := client.LastBySubject(ctx, native.MailboxStream, native.MailboxFencePrefix+strconv.FormatUint(uint64(p), 10))
					if err != nil {
						t.Fatalf("read partition %d's mailbox fence: %v", p, err)
					}
					last = max(last, msg.Sequence)
				}
				return last
			}
			refreshing := newStore(2*refresh+time.Second, time.Minute)
			if err := refreshing.fill(ctx); err != nil {
				t.Fatalf("the fill: %v", err)
			}
			lowered, held := fences(), uint64(0)
			drain, err := refreshing.drain(ctx, func(ctx context.Context, d time.Duration) error {
				err := workloadSleep(ctx, d)
				if held == 0 {
					held = fences()
				}
				return err
			})
			if err != nil || !drain.Finished {
				t.Fatalf("the drain is %+v (%v), want it finished", drain, err)
			}
			if held != lowered {
				t.Errorf("the mailbox fences' last version moved from %d to %d through the hold, want each refresh due in it refused for room", lowered, held)
			}
			testwait.Eventually(t, "the retried refresh to land after the raise", func() bool { return fences() > lowered })
			if err := refreshing.guard(ctx, traced); err != nil || refreshing.record.Guard == nil || *refreshing.record.Guard != "passed" {
				t.Fatalf("the guard answers %v, gone %+v, want no sequence gone but those traced deletes took", err, refreshing.record.Gone)
			}
			before := refreshing.record.Before[0]
			replaced := slices.ContainsFunc(refreshing.record.Gone[0].Excused, func(seq uint64) bool { return seq >= before.FirstSeq && seq <= before.LastSeq })
			if len(refreshing.record.Deletes) == 0 || !replaced {
				t.Errorf("the phase traced deletes %v and excused %v, want the delete of a fence version stored before the lowering edit, at or below %d", refreshing.record.Deletes, refreshing.record.Gone[0].Excused, before.LastSeq)
			}
		})
		return
	}
	full := newStore(3*time.Second, time.Minute)
	var phaseFrom time.Time
	t.Run("the event refuses copies, then raises the limit and drains", func(t *testing.T) {
		phaseFrom = time.Now().UTC()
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
		if setup.Layout == NativeLayoutScan {
			window := fullStoreWindowMaxima(phaseFrom, time.Now(), []byte(proto.Output.String()))
			for p := range setup.Partitions {
				if n := window[strconv.FormatUint(uint64(p), 10)]; n != batch {
					t.Errorf("partition %d's largest count above its checkpoint inside the phase is %d (%v), want Batch, %d", p, n, window, batch)
				}
			}
		}
		if err := full.guard(ctx, traced); err != nil || full.record.Guard == nil || *full.record.Guard != "passed" {
			t.Errorf("the guard answers %v, gone %+v, want no sequence gone but those traced deletes took", err, full.record.Gone)
		}
	})
	t.Run("the stored kinds count a planted key of no kind and hold each whole store's bytes", func(t *testing.T) {
		const stray = "$KV." + topology.FanoutStateBucket + ".stray"
		if _, err := operators.JetStream("KV_"+topology.FanoutStateBucket).Publish(ctx, stray, []byte("no form")); err != nil {
			t.Fatalf("plant %s: %v", stray, err)
		}
		// Withholding fanoutproto's connections holds its stores still while they are read.
		for _, gate := range gates {
			gate.Freeze()
		}
		defer func() {
			for _, gate := range gates {
				gate.Restore()
			}
		}()
		whole := []string{native.MailboxStream, "KV_" + topology.FanoutLivenessBucket, topology.ControlStream}
		info := func() map[string]uint64 {
			bytes := map[string]uint64{}
			for _, stream := range whole {
				var answer struct {
					State struct {
						Bytes   uint64 `json:"bytes"`
						LastSeq uint64 `json:"last_seq"`
					} `json:"state"`
				}
				if err := nativeAPI(ctx, operators.Conn(stream), "$JS.API.STREAM.INFO."+stream, nil, &answer); err != nil {
					t.Fatalf("read %s: %v", stream, err)
				}
				bytes[stream], bytes[stream+" last"] = answer.State.Bytes, answer.State.LastSeq
			}
			return bytes
		}
		burst := map[uint64]bool{}
		for seq := range full.burst {
			burst[seq] = true
		}
		var read StoredKinds
		var held map[string]uint64
		testwait.Eventually(t, "a read of the stores between two equal STREAM.INFO reads", func() bool {
			held = info()
			read, _ = readStoredKinds(ctx, operators.Conn, &phaseFrom, burst, nil)
			return reflect.DeepEqual(held, info())
		})
		for _, s := range read.Stores {
			if s.Error != nil {
				t.Errorf("the read of %s failed: %s", s.Stream, *s.Error)
			}
			noKind, want := s.NoKind.Inside.Count+s.NoKind.Outside.Count, uint64(0)
			if s.Stream == "KV_"+topology.FanoutStateBucket {
				want = 1
			}
			if noKind != want || want == 1 && !slices.Equal(s.NoKindSubjects, []string{stray}) {
				t.Errorf("%s holds %d messages of no kind on %v, want %d", s.Stream, noKind, s.NoKindSubjects, want)
			}
			if !slices.Contains(whole, s.Stream) {
				continue
			}
			summed := s.NoKind.Inside.Bytes + s.NoKind.Outside.Bytes
			for _, k := range read.Kinds {
				if k.Store == s.Stream {
					summed += k.Inside.Bytes + k.Outside.Bytes
				}
			}
			if summed != held[s.Stream] {
				t.Errorf("%s's kinds hold %d bytes, want its STREAM.INFO bytes %d", s.Stream, summed, held[s.Stream])
			}
		}
		if i := slices.IndexFunc(read.Kinds, func(k StoredKind) bool { return k.Store == native.MailboxStream && k.Kind == kindBurstCopy }); i < 0 || read.Kinds[i].Inside.Count == 0 {
			t.Errorf("the read counts no burst copy inside the phase: %s", workloadRaw(read.Kinds))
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

// The drain reads its backlog at its start, before the raise: on the read-once arm, with the
// router's checkpoint below every burst source, the raise's answer held back while the server has
// already raised the limit, and the router committing past the whole burst in that gap, each
// partition's backlog still counts its burst sources above the checkpoint read before the raise.
func TestTheDrainReadsItsBacklogBeforeTheRaise(t *testing.T) {
	ctx := testwait.Context(t)
	const provisioned = 64 << 20
	setup := NativeSetup{Layout: NativeLayoutRouter, Partitions: 2}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: []string{router.Durable()}, Partitions: setup.Partitions})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(ctx, operators.Conn, setup, NativeStreamLimits{Mailboxes: provisioned, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	proxy := testnats.StartProxy(t, rig.URLs()[0])
	mailboxes, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", rig.Operator(native.MailboxStream).Options(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mailboxes.Close)
	conn := func(stream string) *nats.Conn {
		if stream == native.MailboxStream {
			return mailboxes
		}
		return operators.Conn(stream)
	}
	commit := func(seq uint64) error {
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutCheckpoint{SourceStreamID: "notifications-1", SourceSeq: seq, MailboxStreamID: "mailboxes-1"})
		if err != nil {
			return err
		}
		subject := "$KV." + topology.FanoutStateBucket + "." + store.CheckpointKey(store.RouterSlot)
		if _, err := operators.JetStream(fullStoreStateStream).Publish(ctx, subject, value); err != nil {
			return fmt.Errorf("commit the router's checkpoint at %d: %w", seq, err)
		}
		return nil
	}
	if err := commit(10); err != nil {
		t.Fatal(err)
	}
	burst := map[uint64][]uint32{}
	for seq := uint64(11); seq <= 20; seq++ {
		burst[seq] = []uint32{uint32(seq % 2)}
	}
	f := &fullStore{conn: conn, partitions: setup.Partitions, router: true, batch: 1, drainBound: 10 * time.Second, burst: burst,
		record: FullStoreRecord{MaxBytes: provisioned}}
	_, config, _, err := readFullStoreStream(ctx, conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.setMailboxesLimit(ctx, config, 1<<20); err != nil {
		t.Fatal(err)
	}
	f.record.LoweredAt = new(time.Now().UTC())

	// The server raises the limit at once; its answer reaches the drain 5 s later, and the router
	// commits past the whole burst in that gap, once the server holds the provisioned limit.
	held := proxy.SlowAnswers("$JS.API.STREAM.UPDATE."+native.MailboxStream, "", 1, 5*time.Second)
	committed := make(chan error, 1)
	go func() {
		for deadline := time.Now().Add(4 * time.Second); ; testwait.Pause(20 * time.Millisecond) {
			_, config, _, err := readFullStoreStream(ctx, operators.Conn(native.MailboxStream), native.MailboxStream)
			if err == nil && string(config["max_bytes"]) == strconv.Itoa(provisioned) {
				break
			}
			if time.Now().After(deadline) {
				committed <- fmt.Errorf("the server did not raise the limit within 4 s (%v)", err)
				return
			}
		}
		select {
		case <-held.Lost():
			committed <- errors.New("the raise's answer passed on before the router's commit")
			return
		default:
		}
		committed <- commit(20)
	}()
	if _, err := f.drain(ctx, workloadSleep); err != nil {
		t.Fatalf("the drain: %v", err)
	}
	if err := <-committed; err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"0": 5, "1": 5}; !maps.Equal(f.record.Backlog, want) {
		t.Errorf("the backlog at the drain is %v, want %v: the burst sources above the router's checkpoint before the raise", f.record.Backlog, want)
	}
}
