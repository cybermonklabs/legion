//go:build natslive

package fanouttest

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func storedConfig(t *testing.T, ctx context.Context, js jetstream.JetStream, name string) jetstream.StreamConfig {
	t.Helper()
	stream, err := js.Stream(ctx, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return stream.CachedInfo().Config
}

func TestMakeStoresGivesTheLogTheSettingsFanoutRequires(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	js, err := jetstream.New(testnats.Connect(t, cluster.URL()))
	if err != nil {
		t.Fatal(err)
	}
	log := storedConfig(t, ctx, js, bus.Stream)
	if err := logread.CheckSettings(log); err != nil {
		t.Fatalf("the rig's log: %v", err)
	}
	if !slices.Contains(log.Subjects, native.SessionListPrefix+">") || log.Replicas != 3 || log.Metadata[bus.StreamIDMetadataKey] == "" {
		t.Fatalf("the rig's log carries %v on %d copies with identity %q: want the list subjects on 3 copies and an identity", log.Subjects, log.Replicas, log.Metadata[bus.StreamIDMetadataKey])
	}
	mailboxes := storedConfig(t, ctx, js, native.MailboxStream)
	if mailboxes.Discard != jetstream.DiscardOld || mailboxes.MaxBytes != 1<<20 || mailboxes.Replicas != 3 || mailboxes.Metadata[bus.StreamIDMetadataKey] == "" {
		t.Fatalf("the rig's mailboxes: %+v, want the oldest discarded beyond 1 MiB on 3 copies, with an identity", mailboxes)
	}
	bucket := storedConfig(t, ctx, js, "KV_"+native.FanoutBucket)
	if !bucket.AllowMsgTTL || bucket.AllowRollup || !bucket.DenyDelete || bucket.DenyPurge || bucket.MaxMsgsPerSubject != 1 {
		t.Fatalf("the rig's envoy_fanout: %+v, want one value a key, ages on messages, no roll-up and no delete", bucket)
	}
}

func readWindow(t *testing.T, staged *bytes.Buffer, a Arrangement) *Window {
	t.Helper()
	w, err := ReadWindow(staged, a)
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	return w
}

func TestTheDayKeepsItsOrderInALogThatTakesTheListsLate(t *testing.T) {
	_, uri := testnats.Start(t)
	ctx := testnats.Context(t)
	js, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatal(err)
	}
	log := jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.dispatch.>", "notifications.github.>"}}
	if _, err := js.CreateStream(ctx, log); err != nil {
		t.Fatal(err)
	}
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	w := readWindow(t, &staged, Arrangement{Name: "test", Span: 2 * time.Hour, Sets: 1, Faults: true})
	conn := testnats.Connect(t, uri)
	const reads = 2
	quiet := conn.Stats().OutMsgs
	type result struct {
		loaded *Loaded
		err    error
	}
	done := make(chan result, 1)
	go func() {
		loaded, err := Load(ctx, conn, w, LoadConfig{})
		done <- result{loaded, err}
	}()
	for conn.Stats().OutMsgs <= quiet+reads {
		select {
		case r := <-done:
			t.Fatalf("Load ended before it wrote: %+v, %v", r.loaded, r.err)
		case <-time.After(time.Millisecond):
		}
	}
	log.Subjects = append(log.Subjects, native.SessionListPrefix+">")
	if _, err := js.UpdateStream(ctx, log); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil {
		t.Fatalf("Load: %v", r.err)
	}
	if r.loaded.FirstSeq != 1 || r.loaded.LastSeq != 14 {
		t.Fatalf("the day took %d to %d of the log, want 1 to 14", r.loaded.FirstSeq, r.loaded.LastSeq)
	}
}

func TestAStagedDayLoadsAtItsStoredSizesAndEverySliceOfTheReplicaPassesIt(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	w := readWindow(t, &staged, Arrangement{Name: "test", Span: 2 * time.Hour, Sets: 1, Faults: true, Bars: RateBars})
	conn := testnats.Connect(t, cluster.URL())
	border := time.Now()
	loaded, err := Load(ctx, conn, w, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Messages != 7 || loaded.Lists != 7 || loaded.LastSeq-loaded.FirstSeq+1 != 14 || loaded.Grown != 0 {
		t.Fatalf("loaded %+v: want 7 messages and 7 list entries in 14 numbers, none grown", loaded)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	log, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	first, err := log.GetMsg(ctx, loaded.Seqs[0])
	if err != nil {
		t.Fatal(err)
	}
	if first.Subject != watched || len(first.Data) != 900 || first.Header.Get("Nats-Msg-Id") != "pace-100" {
		t.Fatalf("the log's first message of the day: %s, %d bytes, Nats-Msg-Id %q; want %s at its 900 stored bytes with its own id", first.Subject, len(first.Data), first.Header.Get("Nats-Msg-Id"), watched)
	}
	a := "notifications.envoy.list.a"
	var writes []string
	for seq := loaded.FirstSeq; seq <= loaded.LastSeq; seq++ {
		raw, err := log.GetMsg(ctx, seq)
		if err != nil {
			t.Fatal(err)
		}
		if raw.Subject != a {
			continue
		}
		entry, err := FixtureLists{}.DecodeList(raw.Subject, raw.Header, raw.Data)
		if err != nil {
			t.Fatal(err)
		}
		if len(writes) > 0 && entry.WriteBefore != writes[len(writes)-1] {
			t.Fatalf("a's list entry %s names %q before it, want %q", entry.WriteID, entry.WriteBefore, writes[len(writes)-1])
		}
		writes = append(writes, entry.WriteID)
	}
	if len(writes) != 4 {
		t.Fatalf("a has %d list entries in the log, want 4", len(writes))
	}

	marks := []uint64{loaded.Seqs[0], loaded.Seqs[len(loaded.Seqs)-1]}
	run, err := RunReplica(ctx, ReplicaConfig{
		URLs: cluster.URLs(), Process: t.Name(), LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq,
		Marks: marks, InstructionsFrom: border, GiveUp: time.Minute,
	})
	if err != nil {
		t.Fatalf("RunReplica: %v", err)
	}
	if len(run.Slices) != native.FanoutSlices {
		t.Fatalf("the replica ran %d slices, want %d", len(run.Slices), native.FanoutSlices)
	}
	var copies int64
	for _, s := range run.Slices {
		if !s.Done || s.Err != "" || s.Read != 14 || s.CopyErrors != 0 || s.Places == 0 {
			t.Fatalf("slice %d: %+v, want all 14 numbers read and passed with no error and a stored place", s.Slice, s)
		}
		copies += s.Copies
		for _, m := range s.Marks {
			if m.Seconds < 0 {
				t.Fatalf("slice %d never passed mark %d", s.Slice, m.Seq)
			}
		}
	}
	if copies != 13 {
		t.Fatalf("the replica wrote %d copies, want the listener's 13", copies)
	}
	stored, err := ReadCopies(ctx, cluster.URLs())
	if err != nil {
		t.Fatalf("ReadCopies: %v", err)
	}
	judged, all := Judge(w, loaded, run, stored, nil)
	if len(judged.Failures) != 0 || judged.Copies.Owed != 13 || judged.Copies.Stored != 13 || judged.Copies.Unowed != 0 || len(all) != 13 {
		t.Fatalf("the day's copies in the stores: %+v with failures %q, want the listener's 13, each once and in order", judged.Copies, judged.Failures)
	}
}

type heldMail struct {
	jetstream.JetStream
	subject  string
	release  chan struct{}
	reached  chan struct{}
	oneReach sync.Once
}

func (h *heldMail) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if strings.HasPrefix(msg.Subject, h.subject) {
		h.oneReach.Do(func() { close(h.reached) })
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.JetStream.PublishMsg(ctx, msg, opts...)
}

func sameSlice(session string) string {
	for i := 0; ; i++ {
		if other := fmt.Sprintf("passing%d", i); topology.FanoutSliceOf(other) == topology.FanoutSliceOf(session) {
			return other
		}
	}
}

func TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	held := "held"
	passing := sameSlice(held)
	topic := func(session string) string { return "notifications.agent." + session }
	records := []ReplayRecord{
		{List: &ReplayList{Time: stageDay, Session: held, Kind: ListKind, Topics: []string{topic(held)}}},
		{List: &ReplayList{Time: stageDay, Session: passing, Kind: ListKind, Topics: []string{topic(passing)}}},
	}
	const lookAhead, messages = 10, 40
	for i := range messages {
		to := int32(1)
		if i%15 == 0 {
			to = 0
		}
		records = append(records, ReplayRecord{Message: &ReplayMessage{Seq: uint64(100 + i), Time: at(1), Subject: topic([]string{held, passing}[to]), Source: "agent", DataBytes: 600, To: []int32{to}}})
	}
	w := readWindow(t, replayOf(t, []string{held, passing}, records...), Arrangement{Name: "test", Span: time.Hour, Sets: 1})
	border := time.Now()
	loaded, err := Load(ctx, testnats.Connect(t, cluster.URL()), w, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	mail := &heldMail{subject: native.SessionMailboxPrefix + held + ".", release: make(chan struct{}), reached: make(chan struct{})}
	type result struct {
		run ReplicaRun
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := RunReplica(ctx, ReplicaConfig{
			URLs: cluster.URLs(), Process: t.Name(), LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq, InstructionsFrom: border, GiveUp: time.Minute, lookAhead: lookAhead,
			mail: func(js jetstream.JetStream) jetstream.JetStream { mail.JetStream = js; return mail },
		})
		done <- result{run, err}
	}()
	<-mail.reached
	reading, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	if err := AwaitPlaces(reading, cluster.URLs(), loaded.LastSeq); err != nil {
		t.Fatalf("a session that holds its first copy keeps its slice from reading on: %v", err)
	}
	stored, err := ReadCopies(ctx, cluster.URLs())
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != messages-3 {
		t.Fatalf("%d copies are stored while %s holds its first, want the %d of %s", len(stored), held, messages-3, passing)
	}
	close(mail.release)
	r := <-done
	if r.err != nil {
		t.Fatalf("RunReplica: %v", r.err)
	}
	if stored, err = ReadCopies(ctx, cluster.URLs()); err != nil {
		t.Fatal(err)
	}
	judged, _ := Judge(w, loaded, r.run, stored, nil)
	if len(judged.Failures) != 0 || judged.Copies.Stored != messages {
		t.Fatalf("copies after the held one is let go: %+v with failures %q, want all %d once and in order", judged.Copies, judged.Failures, messages)
	}
	slice := r.run.Slices[topology.FanoutSliceOf(held)]
	if slice.MarkedBehind[held] == 0 || slice.MarkedBehind[passing] != 0 || slice.StillBehind != 0 || slice.KeptPeakBytes == 0 {
		t.Fatalf("the slice of %s: marked %v, %d still behind, %d bytes kept; want %s alone marked, and its mark ended", held, slice.MarkedBehind, slice.StillBehind, slice.KeptPeakBytes, held)
	}
}

func TestRigRefusesServersWhoseLeadersDoNotWait(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	rig := &Rig{URLs: cluster.URLs()}
	for _, server := range cluster.Servers {
		rig.Monitors = append(rig.Monitors, server.MonitorURL())
	}
	_, err := rig.RequireLeaderWait(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), "lack the leader's wait") {
		t.Fatalf("servers that do not sync each write, and so do not wait: %v, want a refusal", err)
	}
}
